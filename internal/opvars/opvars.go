// Package opvars owns the typed settings and their append-only history. The
// table is named after the free-form operator variables it also held; those are
// gone, but a key one of them wrote may remain and is kept.
package opvars

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/FireController-FireDevOps/FireController/internal/apiroutes"
	"github.com/FireController-FireDevOps/FireController/internal/core"
	"github.com/FireController-FireDevOps/FireController/internal/opvarsmodel"
	"github.com/FireController-FireDevOps/FireController/internal/settingsmodel"
)

// EnsureSchema creates the single append-only history table. The current
// value of a setting is its highest retained revision; a NULL value records
// an unset. Instance-wide rows use the empty project identity.
func EnsureSchema(ctx context.Context, store *core.Store) error {
	return store.EnsureSchema(ctx, "operator_variables")
}

// Entry is one scope's current state for a key. Set is false after an unset,
// and Value is then omitted.
type Entry struct {
	Set       bool   `json:"set"`
	Value     string `json:"value,omitempty"`
	Revision  int64  `json:"revision"`
	ActorID   string `json:"actor_id"`
	UpdatedAt string `json:"updated_at"`
}

// Receipt reports one write.
type Receipt struct {
	Key      string `json:"key"`
	Scope    string `json:"scope"`
	Revision int64  `json:"revision"`
	Outcome  string `json:"outcome"`
}

// HistoryItem is one retained revision of a key in one scope; Set is false
// for an unset revision.
type HistoryItem struct {
	Revision  int64  `json:"revision"`
	Set       bool   `json:"set"`
	Value     string `json:"value,omitempty"`
	ActorID   string `json:"actor_id"`
	CreatedAt string `json:"created_at"`
}

// Page is one newest-first history page.
type Page struct {
	Items   []HistoryItem `json:"items"`
	Cursor  string        `json:"cursor,omitempty"`
	HasMore bool          `json:"has_more"`
}

func invalid() error {
	return core.Fail("validation_failed", "Use a supported scope for this setting, and a cursor returned by this history.", 400)
}
func unavailable() error {
	return core.Fail("storage_unavailable", "Stored settings are unavailable.", 503)
}

func validActor(s string) bool {
	return s != "" && len(s) <= 128 && utf8.ValidString(s) && strings.IndexFunc(s, func(r rune) bool { return unicode.IsControl(r) || unicode.IsSpace(r) }) < 0
}
func validStamp(v string) bool {
	t, e := time.Parse(time.RFC3339Nano, v)
	return e == nil && !t.IsZero() && strings.HasSuffix(v, "Z")
}

func storageProject(scope, project string) string {
	if scope == opvarsmodel.ScopeInstance {
		return ""
	}
	return project
}

// Register mounts the project-scoped settings routes. Setting stores serve the registry settings kept in their own records.
func Register(mux apiroutes.Registrar, store *core.Store, settingStores ...Store) {
	registerSettings(mux, store, byName(settingStores))
}

func respond(w http.ResponseWriter, v any, err error) {
	if err != nil {
		core.WriteError(w, err)
		return
	}
	core.WriteJSON(w, 200, v)
}

func readScope(store *core.Store, w http.ResponseWriter, r *http.Request, keys ...string) (core.Scope, queryValues, bool) {
	scope, err := apiroutes.Authorize(store, r)
	var q queryValues
	if err == nil {
		q.values, err = core.QueryKeys(r, "invalid_query", keys...)
	}
	if err != nil {
		core.WriteError(w, err)
		return core.Scope{}, q, false
	}
	return scope, q, true
}

type queryValues struct{ values map[string][]string }

func (u queryValues) get(k string) (string, bool) {
	v, ok := u.values[k]
	if !ok || len(v) != 1 {
		return "", false
	}
	return v[0], true
}

func scanEntry(value sql.NullString, rev int64, actor, at string) (Entry, error) {
	e := Entry{Revision: rev, ActorID: actor, UpdatedAt: at}
	if value.Valid {
		if !opvarsmodel.ValidValue(value.String) {
			return Entry{}, unavailable()
		}
		e.Set, e.Value = true, value.String
	}
	if rev < 1 || !validActor(actor) || !validStamp(at) {
		return Entry{}, unavailable()
	}
	return e, nil
}

var storedValue = `CASE WHEN typeof(value)='text' AND length(CAST(value AS BLOB))<=` + strconv.Itoa(opvarsmodel.MaxValueBytes) + ` THEN value END, value IS NULL`

// currentQuery seeks straight to each scope's newest revision of one key.
var currentQuery = `SELECT h.project_id,h.revision,` + storedValue + `,h.actor_id,h.created_at
 FROM (SELECT ?1 AS project_id UNION SELECT ?2) s CROSS JOIN operator_variable_history h
 ON h.project_id=s.project_id AND h.key=?3
 AND h.revision=(SELECT m.revision FROM operator_variable_history m WHERE m.project_id=s.project_id AND m.key=?3 ORDER BY m.revision DESC LIMIT 1)`

// current returns the newest entry of one stored key for the instance and the
// project. A scope that has never written the key has revision 0.
func current(ctx context.Context, tx *sql.Tx, project, key string) (instance, override Entry, err error) {
	rows, err := tx.QueryContext(ctx, currentQuery, "", project, key)
	if err != nil {
		return Entry{}, Entry{}, err
	}
	defer rows.Close()
	for rows.Next() {
		var p, actor, at string
		var rev int64
		var value sql.NullString
		var unset bool
		if err = rows.Scan(&p, &rev, &value, &unset, &actor, &at); err != nil {
			return Entry{}, Entry{}, err
		}
		if !value.Valid && !unset {
			return Entry{}, Entry{}, unavailable()
		}
		e, err := scanEntry(value, rev, actor, at)
		if err != nil {
			return Entry{}, Entry{}, err
		}
		if p == "" {
			instance = e
		} else {
			override = e
		}
	}
	return instance, override, rows.Err()
}

// writeBody requires value to be present: a string sets, an explicit null
// unsets. A missing value is rejected rather than read as an unset.
type writeBody struct {
	Scope            string          `json:"scope"`
	Value            json.RawMessage `json:"value"`
	ExpectedRevision *int64          `json:"expected_revision,omitempty"`
}

type writeRequest struct {
	Key              string  `json:"key"`
	Scope            string  `json:"scope"`
	Value            *string `json:"value"`
	ExpectedRevision *int64  `json:"expected_revision,omitempty"`
}

func writeValue(ctx context.Context, tx *sql.Tx, target, storageKey, actor string, req writeRequest) (Receipt, error) {
	var rev int64
	var value sql.NullString
	var unset bool
	err := tx.QueryRowContext(ctx, `SELECT revision,`+storedValue+` FROM operator_variable_history WHERE project_id=? AND key=? ORDER BY revision DESC LIMIT 1`, target, storageKey).Scan(&rev, &value, &unset)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return Receipt{}, err
	}
	if err == nil && ((!value.Valid && !unset) || (value.Valid && !opvarsmodel.ValidValue(value.String))) {
		return Receipt{}, unavailable()
	}
	if descriptor, typed := settingsmodel.StoredDescriptor(storageKey); typed && value.Valid && !descriptor.ValidValue(value.String) {
		return Receipt{}, unavailable()
	}
	if req.ExpectedRevision != nil && *req.ExpectedRevision != rev {
		return Receipt{}, &core.Error{Code: "setting_revision_conflict", Message: "Reload the setting before replacing it.", Status: 409, Details: map[string]int64{"current_revision": rev}}
	}
	if req.Value == nil && !value.Valid || req.Value != nil && value.Valid && value.String == *req.Value {
		return Receipt{req.Key, req.Scope, rev, "unchanged"}, nil
	}
	at := core.ReceiptTimestamp(time.Now())
	var stored any
	if req.Value != nil {
		stored = *req.Value
	}
	if _, err = tx.ExecContext(ctx, `INSERT INTO operator_variable_history(project_id,key,revision,value,actor_id,created_at) VALUES(?,?,?,?,?,?)`, target, storageKey, rev+1, stored, actor, at); err != nil {
		return Receipt{}, err
	}
	return Receipt{req.Key, req.Scope, rev + 1, "updated"}, nil
}

func selectedRevision(v string) (int64, error) {
	n, err := strconv.ParseInt(v, 10, 64)
	if err != nil || n < 1 || strconv.FormatInt(n, 10) != v {
		return 0, invalid()
	}
	return n, nil
}

func history(store *core.Store) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		scope, q, ok := readScope(store, w, r, "scope", "limit", "cursor")
		if !ok {
			return
		}
		key := r.PathValue("key")
		selected, present := q.get("scope")
		if !present {
			selected = opvarsmodel.ScopeInstance
		}
		descriptor, registered := settingsmodel.Lookup(key)
		if !registered {
			core.WriteError(w, core.Fail("unknown_setting", "No setting is registered for this key.", 400))
			return
		}
		if !descriptor.ValidScope(selected) {
			core.WriteError(w, invalid())
			return
		}
		if descriptor.Store != "" {
			core.WriteError(w, core.Fail("setting_history_unavailable", "This setting is kept in its own revisioned record; read that record's history instead.", 409))
			return
		}
		stored := descriptor.StorageKey()
		limit := 25
		var err error
		if _, ok := q.values["limit"]; ok {
			limit, err = core.PageLimit(r)
		}
		if err != nil {
			core.WriteError(w, err)
			return
		}
		filter := "operator-variable-history:" + selected + ":" + stored
		cursor, _ := q.get("cursor")
		after, err := store.ParseCursor(scope, filter, cursor)
		var before int64
		if err == nil && after != "" {
			before, err = selectedRevision(after)
		}
		if err != nil {
			core.WriteError(w, err)
			return
		}
		target := storageProject(selected, scope.ProjectID)
		out := Page{Items: make([]HistoryItem, 0, limit)}
		err = store.Read(r.Context(), scope, func(ctx context.Context, tx *sql.Tx) error {
			if err := settingCollision(ctx, tx, scope.ProjectID, key); err != nil {
				return err
			}
			if descriptor.WorkerID != "" {
				if err := core.CheckWorker(ctx, tx, scope.ProjectID, descriptor.WorkerID); err != nil {
					return err
				}
			}
			query, args := `SELECT revision,`+storedValue+`,actor_id,created_at FROM operator_variable_history WHERE project_id=? AND key=?`, []any{target, stored}
			if before > 0 {
				query += ` AND revision<?`
				args = append(args, before)
			}
			rows, err := tx.QueryContext(ctx, query+` ORDER BY revision DESC LIMIT ?`, append(args, limit+1)...)
			if err != nil {
				return err
			}
			defer rows.Close()
			for rows.Next() {
				var rev int64
				var value sql.NullString
				var actor, at string
				var unset bool
				if err = rows.Scan(&rev, &value, &unset, &actor, &at); err != nil {
					return err
				}
				if !value.Valid && !unset || value.Valid && !descriptor.ValidValue(value.String) {
					return unavailable()
				}
				e, err := scanEntry(value, rev, actor, at)
				if err != nil {
					return err
				}
				if len(out.Items) == limit {
					out.HasMore = true
					break
				}
				out.Items = append(out.Items, HistoryItem{e.Revision, e.Set, e.Value, e.ActorID, e.UpdatedAt})
			}
			if err = rows.Err(); err != nil {
				return err
			}
			if out.HasMore {
				out.Cursor = store.Cursor(scope, filter, strconv.FormatInt(out.Items[len(out.Items)-1].Revision, 10))
			}
			return nil
		})
		respond(w, out, err)
	}
}
