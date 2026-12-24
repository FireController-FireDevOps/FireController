package instancehealth

import (
	"context"
	"database/sql"
	"net/http"
	"strconv"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/apiroutes"
	"github.com/FireController-FireDevOps/FireController/internal/core"
)

const (
	phoneAlertRetention = 90 * 24 * time.Hour
	phoneAlertKeep      = 200
)

// PhoneAlert is one notice the operators' phone topic accepted.
type PhoneAlert struct {
	ID       int64  `json:"id"`
	SentAt   string `json:"sent_at"`
	Title    string `json:"title"`
	Priority string `json:"priority"`
	Body     string `json:"body"`
	IssueID  string `json:"issue_id,omitempty"`
}

// PhoneAlertList is the sent notices, newest first.
type PhoneAlertList struct {
	Items []PhoneAlert `json:"items"`
}

// recordPhoneAlert keeps a sent notice and drops the ones past the limits.
func recordPhoneAlert(ctx context.Context, tx *sql.Tx, now time.Time, alert PhoneAlert) error {
	if _, err := tx.ExecContext(ctx, `INSERT INTO phone_alerts(sent_at,title,priority,body,issue_id) VALUES(?,?,?,?,?)`,
		stamp(now), short(alert.Title, 200), alert.Priority, short(alert.Body, 800), alert.IssueID); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, `DELETE FROM phone_alerts WHERE sent_at<? OR id<=(SELECT max(id) FROM phone_alerts)-?`, stamp(now.Add(-phoneAlertRetention)), phoneAlertKeep)
	return err
}

func listPhoneAlerts(store *core.Store) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		query, err := core.QueryKeys(r, "validation_failed", "limit")
		if err != nil {
			core.WriteError(w, err)
			return
		}
		limit := 50
		if values, ok := query["limit"]; ok {
			n, err := strconv.Atoi(values[0])
			if err != nil || len(values) != 1 || n < 1 || n > phoneAlertKeep {
				core.WriteError(w, core.Fail("validation_failed", "Use a limit from 1 through 200.", 400))
				return
			}
			limit = n
		}
		scope, err := apiroutes.Authorize(store, r)
		if err != nil {
			core.WriteError(w, err)
			return
		}
		result := PhoneAlertList{Items: []PhoneAlert{}}
		err = store.Read(r.Context(), scope, func(ctx context.Context, tx *sql.Tx) error {
			result.Items = result.Items[:0]
			if _, err := visible(ctx, tx, scope); err != nil {
				return err
			}
			rows, err := tx.QueryContext(ctx, `SELECT id,sent_at,title,priority,body,issue_id FROM phone_alerts ORDER BY id DESC LIMIT ?`, limit)
			if err != nil {
				return err
			}
			defer rows.Close()
			for rows.Next() {
				var a PhoneAlert
				if err := rows.Scan(&a.ID, &a.SentAt, &a.Title, &a.Priority, &a.Body, &a.IssueID); err != nil {
					return err
				}
				result.Items = append(result.Items, a)
			}
			return rows.Err()
		})
		respond(w, result, err)
	}
}
