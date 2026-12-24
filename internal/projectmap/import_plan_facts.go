package projectmap

import (
	"context"
	"database/sql"
	"encoding/json"
)

// importPlanReader is the read surface planImport needs; *sql.Tx satisfies it.
type importPlanReader interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

type importMember struct {
	entryID  string
	revision int64
}

type importEntryRow struct {
	summary Summary
	raw     sql.NullString
}

type importRevisionKey struct {
	entryID  string
	revision int64
}

type importRevisionRow struct {
	value Revision
	raw   sql.NullString
}

// importPlanFacts holds every row planImport reads, loaded with a fixed
// number of indexed queries however many entries the document has. A
// 100-entry preview used to make about 700 single-row reads inside one 2 s
// read budget, which a slow machine could exceed (23 Dec 2026). Rows are kept
// as read; planImport checks each exactly as the single-row readers did, in
// the same order, so its plan and refusals are unchanged. Every row loop
// checks Err: a read cut short (deadline, cancel, busy database) must refuse,
// not pass as a shorter list that would plan a mapped item as new.
type importPlanFacts struct {
	mappings, approvals, history map[string]ImportMapping
	identities                   map[string]string
	members                      map[string]importMember
	entries                      map[string]importEntryRow
	revisions                    map[importRevisionKey]importRevisionRow
}

func loadImportPlanFacts(ctx context.Context, q importPlanReader, project string, doc ImportDocument) (importPlanFacts, error) {
	f := importPlanFacts{
		mappings: map[string]ImportMapping{}, approvals: map[string]ImportMapping{}, history: map[string]ImportMapping{},
		identities: map[string]string{}, members: map[string]importMember{},
		entries: map[string]importEntryRow{}, revisions: map[importRevisionKey]importRevisionRow{},
	}
	keys := make([]string, 0, len(doc.Entries))
	for _, item := range doc.Entries {
		keys = append(keys, item.SourceKey)
	}
	encoded, err := json.Marshal(keys)
	if err != nil {
		return f, err
	}
	source := doc.Source.Key
	// Keep requested keys outermost even without planner statistics, so each
	// row is reached by its exact project/source/item primary-key seek.
	byKey := func(table, columns, also string, scan func(*sql.Rows) error) error {
		rows, err := q.QueryContext(ctx, `SELECT t.item_key,`+columns+` FROM json_each(?) j CROSS JOIN `+table+` t ON t.project_id=? AND t.source_key=? AND t.item_key=j.value`+also, string(encoded), project, source)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			if err := scan(rows); err != nil {
				return err
			}
		}
		if err := rows.Err(); err != nil {
			return err
		}
		return rows.Close()
	}
	mapping := func(into map[string]ImportMapping) func(*sql.Rows) error {
		return func(rows *sql.Rows) error {
			var m ImportMapping
			if err := rows.Scan(&m.SourceKey, &m.EntryID, &m.EntryRevision, &m.SourceRevision); err != nil {
				return err
			}
			into[m.SourceKey] = m
			return nil
		}
	}
	if err = byKey("project_map_import_items", "t.entry_id,t.entry_revision,t.source_revision", "", mapping(f.mappings)); err != nil {
		return f, err
	}
	if err = byKey("project_map_import_identities", "t.entry_id", "", func(rows *sql.Rows) error {
		var key, id string
		if err := rows.Scan(&key, &id); err != nil {
			return err
		}
		f.identities[key] = id
		return nil
	}); err != nil {
		return f, err
	}
	if err = byKey("project_map_import_approvals", "t.entry_id,t.entry_revision,t.source_revision", "", mapping(f.approvals)); err != nil {
		return f, err
	}
	if err = byKey("project_map_import_membership", "t.entry_id,t.source_revision", "", func(rows *sql.Rows) error {
		var key string
		var m importMember
		if err := rows.Scan(&key, &m.entryID, &m.revision); err != nil {
			return err
		}
		f.members[key] = m
		return nil
	}); err != nil {
		return f, err
	}
	// The newest approval per key, as readImportApprovalHistory(..., 0).
	if err = byKey("project_map_import_approval_history", "t.entry_id,t.entry_revision,t.source_revision",
		` AND t.source_revision=(SELECT max(x.source_revision) FROM project_map_import_approval_history x WHERE x.project_id=t.project_id AND x.source_key=t.source_key AND x.item_key=t.item_key)`, mapping(f.history)); err != nil {
		return f, err
	}

	ids := make([]string, 0, len(f.mappings))
	for _, m := range f.mappings {
		if validImportMapping(m) {
			ids = append(ids, m.EntryID)
		}
	}
	if len(ids) == 0 {
		return f, nil
	}
	if encoded, err = json.Marshal(ids); err != nil {
		return f, err
	}
	rows, err := q.QueryContext(ctx, `SELECT e.id,e.kind,e.title,e.state,e.archived,e.revision,CASE WHEN length(CAST(e.state_json AS BLOB))<=? THEN e.state_json ELSE NULL END
 FROM json_each(?) j CROSS JOIN project_map_entries e ON e.project_id=? AND e.id=j.value`, maxEntryBytes, string(encoded), project)
	if err != nil {
		return f, err
	}
	defer rows.Close()
	var pairs [][2]any
	for rows.Next() {
		var row importEntryRow
		if err = rows.Scan(&row.summary.ID, &row.summary.Kind, &row.summary.Title, &row.summary.State, &row.summary.Archived, &row.summary.Revision, &row.raw); err != nil {
			return f, err
		}
		f.entries[row.summary.ID] = row
		pairs = append(pairs, [2]any{row.summary.ID, row.summary.Revision})
	}
	if err = rows.Err(); err != nil {
		return f, err
	}
	if err = rows.Close(); err != nil {
		return f, err
	}
	if len(pairs) == 0 {
		return f, nil
	}
	if encoded, err = json.Marshal(pairs); err != nil {
		return f, err
	}
	history, err := q.QueryContext(ctx, `SELECT h.entry_id,h.revision,h.actor_id,h.created_at,CASE WHEN length(CAST(h.state_json AS BLOB))<=? THEN h.state_json ELSE NULL END
 FROM json_each(?) j CROSS JOIN project_map_entry_history h ON h.project_id=? AND h.entry_id=json_extract(j.value,'$[0]') AND h.revision=json_extract(j.value,'$[1]')`, maxEntryBytes, string(encoded), project)
	if err != nil {
		return f, err
	}
	defer history.Close()
	for history.Next() {
		var id string
		var row importRevisionRow
		if err = history.Scan(&id, &row.value.Revision, &row.value.ActorID, &row.value.CreatedAt, &row.raw); err != nil {
			return f, err
		}
		f.revisions[importRevisionKey{id, row.value.Revision}] = row
	}
	if err = history.Err(); err != nil {
		return f, err
	}
	return f, history.Close()
}

func validImportMapping(m ImportMapping) bool {
	return entryID.MatchString(m.EntryID) && m.EntryRevision >= 1 && m.SourceRevision >= 1
}

// The accessors below return what the matching single-row readers returned.

func (f importPlanFacts) mapping(from map[string]ImportMapping, key string) (ImportMapping, bool, error) {
	m, ok := from[key]
	if !ok {
		return ImportMapping{SourceKey: key}, false, nil
	}
	if !validImportMapping(m) {
		return m, false, unavailable()
	}
	return m, true, nil
}

func (f importPlanFacts) identity(key string) (string, bool, error) {
	id, ok := f.identities[key]
	if !ok {
		return "", false, nil
	}
	if !entryID.MatchString(id) {
		return "", false, unavailable()
	}
	return id, true, nil
}

func (f importPlanFacts) membership(key string) (string, int64, bool, error) {
	m, ok := f.members[key]
	if !ok {
		return "", 0, false, nil
	}
	if !entryID.MatchString(m.entryID) || m.revision < 1 {
		return "", 0, false, unavailable()
	}
	return m.entryID, m.revision, true, nil
}

func (f importPlanFacts) entry(project, id string) (Entry, error) {
	row, ok := f.entries[id]
	if !ok {
		return Entry{}, notFound()
	}
	return checkEntryRow(project, id, row.summary, row.raw)
}

func (f importPlanFacts) revision(project, id string, rev int64) (Revision, error) {
	if !validID(project) || !entryID.MatchString(id) || rev < 1 {
		return Revision{}, invalid()
	}
	row, ok := f.revisions[importRevisionKey{id, rev}]
	if !ok {
		return Revision{}, notFound()
	}
	return checkRevisionRow(project, id, rev, row.value, row.raw)
}
