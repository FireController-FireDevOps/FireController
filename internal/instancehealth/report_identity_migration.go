package instancehealth

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/url"
	"strings"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/core"
	"github.com/FireController-FireDevOps/FireController/internal/healthidentity"
)

const reportOperation = "instance.health.report"
const expiredReportReceipt = `{"outcome":"expired"}`

type legacyReportReceipt struct {
	row                   int64
	project, target, data string
}

func walkLegacyReportReceipts(ctx context.Context, conn *sql.Tx, visit func(legacyReportReceipt) error) error {
	var after int64
	for {
		rows, err := conn.QueryContext(ctx, `SELECT rowid,project_id,target,response_json
 FROM receipts WHERE operation=? AND instance_id=(SELECT value FROM metadata WHERE key='instance_id')
 AND rowid>? ORDER BY rowid LIMIT 64`, reportOperation, after)
		if err != nil {
			return err
		}
		var batch []legacyReportReceipt
		for rows.Next() {
			var r legacyReportReceipt
			if err := rows.Scan(&r.row, &r.project, &r.target, &r.data); err != nil {
				rows.Close()
				return err
			}
			batch = append(batch, r)
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			return err
		}
		if len(batch) == 0 {
			return nil
		}
		for _, r := range batch {
			if err := visit(r); err != nil {
				return err
			}
			after = r.row
		}
	}
}

// The authenticated receipt domain provides the project and worker. The
// legacy label is checked against that scope, never split to infer an owner.
func legacyReportIdentity(r legacyReportReceipt, report ReportResult) (string, string) {
	if report.Issue == nil || !ReportedKinds[report.Issue.Kind] ||
		!issueIDPattern.MatchString(report.Issue.ID) || r.project == "" ||
		(report.Outcome != "open" && report.Outcome != "resolved") || report.Issue.State != report.Outcome {
		return "", ""
	}
	kind := report.Issue.Kind
	worker, ok := strings.CutSuffix(r.target, ":"+kind)
	if !ok || core.ValidateRetainedWorkerID(worker) != nil {
		return "", ""
	}
	base := r.project + "/" + url.PathEscape(worker)
	var reference string
	if report.Issue.Subject != base {
		reference, ok = strings.CutPrefix(report.Issue.Subject, base+"/")
		if !ok || kind != "controller_fault" || !referencePattern.MatchString(reference) || strings.HasPrefix(reference, bootstrapCredentialPrefix) {
			return "", ""
		}
	}
	_, identity := healthidentity.Report(r.project, worker, kind, reference)
	return identity, worker
}

// BackfillInstalledV7ReportIdentity binds retained reports during the exact
// installed-base cutover, after rebuilding the authored current catalog.
// The daemon owns the source fingerprint and the surrounding transaction.
func BackfillInstalledV7ReportIdentity(ctx context.Context, conn *sql.Tx) error {
	if _, err := conn.ExecContext(ctx, `CREATE TEMP TABLE health_report_owner_proof (
 issue_id TEXT NOT NULL, kind TEXT NOT NULL, subject TEXT NOT NULL, first_seen TEXT NOT NULL,
 identity TEXT NOT NULL, origin INTEGER NOT NULL, PRIMARY KEY(issue_id,kind,subject,first_seen,identity)
)`); err != nil {
		return err
	}
	if err := walkLegacyReportReceipts(ctx, conn, func(r legacyReportReceipt) error {
		var report ReportResult
		if json.Unmarshal([]byte(r.data), &report) != nil {
			return nil
		}
		identity, worker := legacyReportIdentity(r, report)
		if identity == "" {
			return nil
		}
		i := report.Issue
		origin := i.State == "open" && i.Occurrences == 1 && i.FirstSeenAt != "" && i.FirstSeenAt == i.LastSeenAt
		_, err := conn.ExecContext(ctx, `INSERT INTO health_report_owner_proof
 SELECT ?,?,?,?,?,? WHERE EXISTS(SELECT 1 FROM workers WHERE project_id=? AND id=?)
 ON CONFLICT(issue_id,kind,subject,first_seen,identity) DO UPDATE SET origin=max(origin,excluded.origin)`,
			i.ID, i.Kind, i.Subject, i.FirstSeenAt, identity, origin, r.project, worker)
		return err
	}); err != nil {
		return err
	}

	// Only one exact retained identity may be seen, and it must attest the
	// original opening receipt for the same row. No inferred legacy owner.
	if _, err := conn.ExecContext(ctx, `UPDATE instance_health_issues AS issue SET report_identity=COALESCE((
 SELECT min(identity) FROM health_report_owner_proof proof WHERE proof.issue_id=issue.id
 AND proof.kind=issue.kind AND proof.subject=issue.subject AND proof.first_seen=issue.first_seen_at
 HAVING count(*)=1 AND max(origin)=1
 ),'') WHERE kind IN ('controller_fault','wake_failed','wake_stuck')`); err != nil {
		return err
	}

	closed := stamp(time.Now().UTC())
	if _, err := conn.ExecContext(ctx, `UPDATE instance_health_issues SET state='resolved',
 resolved_at=?,resolution_note='Retained report ownership could not be proved.',clear_pushed_at=?
 WHERE state='open' AND report_identity='' AND kind IN ('controller_fault','wake_failed','wake_stuck')`, closed, closed); err != nil {
		return err
	}

	if err := walkLegacyReportReceipts(ctx, conn, func(r legacyReportReceipt) error {
		response := expiredReportReceipt
		var report ReportResult
		if json.Unmarshal([]byte(r.data), &report) == nil {
			if report.Outcome == "unchanged" && report.Issue == nil {
				return nil
			}
			identity, _ := legacyReportIdentity(r, report)
			if identity != "" {
				var retained bool
				i := report.Issue
				if err := conn.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM instance_health_issues
 WHERE id=? AND kind=? AND subject=? AND first_seen_at=? AND report_identity=?)`,
					i.ID, i.Kind, i.Subject, i.FirstSeenAt, identity).Scan(&retained); err != nil {
					return err
				}
				if retained {
					report.Identity = identity
					encoded, err := json.Marshal(report)
					if err != nil {
						return err
					}
					response = string(encoded)
				}
			}
		}
		_, err := conn.ExecContext(ctx, "UPDATE receipts SET response_json=? WHERE rowid=? AND operation=?", response, r.row, reportOperation)
		return err
	}); err != nil {
		return err
	}
	_, err := conn.ExecContext(ctx, "DROP TABLE temp.health_report_owner_proof")
	return err
}
