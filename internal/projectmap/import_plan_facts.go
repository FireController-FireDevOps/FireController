package projectmap

import (
	"context"
	"database/sql"
	"encoding/json"
)

// importPlanReader is the read surface planImport's batched reads need; *sql.Tx
// satisfies it.
type importPlanReader interface {
	importIdentityReader
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}

// planned is one decoded per-item row: what the single-row reader returned.
type planned[T any] struct {
	value T
	found bool
	err   error
}

// importPlanFacts holds the per-item and per-entry rows planImport reads,
// loaded with a fixed number of indexed queries however many entries the
// document has. A 100-entry preview used to make well over a thousand
// single-row reads inside one 2 s read budget, which a busy machine could
// exceed (23 Dec 2026). Each batched query selects the same bounded columns
// as its single-row reader and decodes them with the same function, so every
// check and refusal is unchanged; planImport consults them in the same order.
type importPlanFacts struct {
	mappings, approvals, history map[string]planned[ImportMapping]
	identities                   map[string]planned[string]
	members                      map[string]planned[importMember]
	initials                     map[string]planned[ImportMapping]
	firstApprovals               map[string]firstImportApprovalRow
	latest                       map[string]planned[int64]
	firstCaptured                map[string]bool
	entries                      map[string]planned[Entry]
	newer                        map[string]bool
}

type importMember struct {
	entryID  string
	revision int64
}

// keyedRow scans one batched row: the requested key first, then exactly the
// single-row reader's columns, then any extra trailing columns.
type keyedRow struct {
	rows    *sql.Rows
	key     string
	extra   []any
	scanErr error
}

func (k *keyedRow) Scan(dest ...any) error {
	k.scanErr = k.rows.Scan(append(append([]any{&k.key}, dest...), k.extra...)...)
	return k.scanErr
}

// eachKeyed runs query and calls decode once per row. A scan failure, or a read
// cut short, fails the whole load: a shorter list must never pass as complete.
func eachKeyed(ctx context.Context, q importPlanReader, extra []any, decode func(*keyedRow), query string, args ...any) error {
	rows, err := q.QueryContext(ctx, query, args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	columns, err := rows.Columns()
	if err != nil {
		return err
	}
	// Read the key first so decode can check the row against it; a row can be
	// scanned again, and decode then scans exactly its reader's columns.
	peek := make([]any, len(columns))
	for n := range peek {
		peek[n] = new(any)
	}
	for rows.Next() {
		row := &keyedRow{rows: rows, extra: extra}
		if err = rows.Scan(append([]any{&row.key}, peek[1:]...)...); err != nil {
			return err
		}
		decode(row)
		if row.scanErr != nil {
			return row.scanErr
		}
	}
	if err = rows.Err(); err != nil {
		return err
	}
	return rows.Close()
}

func loadImportPlanFacts(ctx context.Context, q importPlanReader, project string, doc ImportDocument) (importPlanFacts, error) {
	f := importPlanFacts{
		mappings: map[string]planned[ImportMapping]{}, approvals: map[string]planned[ImportMapping]{}, history: map[string]planned[ImportMapping]{},
		identities: map[string]planned[string]{}, members: map[string]planned[importMember]{}, initials: map[string]planned[ImportMapping]{},
		firstApprovals: map[string]firstImportApprovalRow{}, latest: map[string]planned[int64]{}, firstCaptured: map[string]bool{},
		entries: map[string]planned[Entry]{}, newer: map[string]bool{},
	}
	keys := make([]string, 0, len(doc.Entries))
	for _, item := range doc.Entries {
		keys = append(keys, item.SourceKey)
	}
	encoded, err := json.Marshal(keys)
	if err != nil {
		return f, err
	}
	requested, source := string(encoded), doc.Source.Key
	// Keep requested keys outermost even without SQLite planner statistics:
	// every key must seek the table primary key, not scan retained source rows.
	from := func(table string) string {
		return ` FROM json_each(?) j CROSS JOIN ` + table + ` t ON t.project_id=? AND t.source_key=? AND t.item_key=j.value`
	}
	mapping := func(into map[string]planned[ImportMapping]) func(*keyedRow) {
		return func(row *keyedRow) {
			var p planned[ImportMapping]
			p.value, p.found, p.err = decodeImportMapping("", row)
			p.value.SourceKey = row.key
			into[row.key] = p
		}
	}
	mappingColumns := importApprovalEntryIDProjection + `,` + importApprovalRevisionsProjection
	if err = eachKeyed(ctx, q, nil, mapping(f.mappings), `SELECT j.value,`+mappingColumns+from("project_map_import_items"), importApprovalEntryIDBytes, requested, project, source); err != nil {
		return f, err
	}
	if err = eachKeyed(ctx, q, nil, func(row *keyedRow) {
		var p planned[string]
		p.value, p.found, p.err = decodeImportIdentity(row)
		f.identities[row.key] = p
	}, `SELECT j.value,`+importIdentityColumns+from("project_map_import_identities"), len("map_entry_")+32, requested, project, source); err != nil {
		return f, err
	}
	if err = eachKeyed(ctx, q, nil, mapping(f.approvals), `SELECT j.value,`+mappingColumns+from("project_map_import_approvals"), importApprovalEntryIDBytes, requested, project, source); err != nil {
		return f, err
	}
	if err = eachKeyed(ctx, q, nil, func(row *keyedRow) {
		var p planned[importMember]
		p.value.entryID, p.value.revision, p.found, p.err = decodeImportMembership(row)
		f.members[row.key] = p
	}, `SELECT j.value,`+importMembershipColumns+from("project_map_import_membership"), len("map_entry_")+32, requested, project, source); err != nil {
		return f, err
	}
	if err = eachKeyed(ctx, q, nil, func(row *keyedRow) {
		var p planned[ImportMapping]
		p.value, p.found, p.err = decodeImportInitialCapture("", row)
		if p.found {
			p.value.SourceKey = row.key
		}
		f.initials[row.key] = p
	}, `SELECT j.value,`+importInitialCaptureColumns+from("project_map_import_initial_captures"), requested, project, source); err != nil {
		return f, err
	}
	// The first approval per key, as verifyFirstImportApproval's ORDER BY ... LIMIT 1.
	if err = eachKeyed(ctx, q, nil, func(row *keyedRow) {
		r, _ := scanFirstImportApproval(row)
		f.firstApprovals[row.key] = r
	}, `SELECT j.value,`+firstImportApprovalColumns+`
		FROM json_each(?) j JOIN project_map_import_approval_history a ON a.rowid=(SELECT x.rowid FROM project_map_import_approval_history x
			WHERE x.project_id=? AND x.source_key=? AND x.item_key=j.value ORDER BY x.source_revision LIMIT 1)`+firstImportApprovalJoins,
		importApprovalEntryIDBytes, requested, project, source); err != nil {
		return f, err
	}
	// The newest approval per key, as readImportApprovalHistory(..., 0).
	if err = eachKeyed(ctx, q, nil, mapping(f.history), `SELECT j.value,`+mappingColumns+`
		FROM json_each(?) j JOIN project_map_import_approval_history t ON t.rowid=(SELECT x.rowid FROM project_map_import_approval_history x
			WHERE x.project_id=? AND x.source_key=? AND x.item_key=j.value ORDER BY x.source_revision DESC LIMIT 1)`,
		importApprovalEntryIDBytes, requested, project, source); err != nil {
		return f, err
	}
	if err = eachKeyed(ctx, q, nil, func(row *keyedRow) {
		var p planned[int64]
		p.value, p.found, p.err = decodeImportLatestOccurrence(row)
		f.latest[row.key] = p
	}, `SELECT j.value,`+importLatestOccurrenceColumns+from("project_map_import_latest_occurrences"), requested, project, source); err != nil {
		return f, err
	}
	if err = eachKeyed(ctx, q, nil, func(row *keyedRow) {
		if row.Scan() == nil {
			f.firstCaptured[row.key] = true
		}
	}, `SELECT j.value FROM json_each(?) j WHERE EXISTS(SELECT 1 FROM project_map_import_first_captures
		WHERE project_id=? AND source_key=? AND item_key=j.value)`, requested, project, source); err != nil {
		return f, err
	}

	ids := make([]string, 0, len(f.mappings))
	for _, m := range f.mappings {
		if m.found && m.err == nil {
			ids = append(ids, m.value.EntryID)
		}
	}
	if len(ids) == 0 {
		return f, nil
	}
	if encoded, err = json.Marshal(ids); err != nil {
		return f, err
	}
	// readEntry's columns, then the newer-history flag readCoherentMappedEntry
	// would read next. A malformed revision fails decodeEntryRow first. The
	// keys come through a subquery: json_each has its own id column.
	var newer bool
	err = eachKeyed(ctx, q, []any{&newer}, func(row *keyedRow) {
		var p planned[Entry]
		p.value, p.err = decodeEntryRow(row, project, row.key)
		p.found = true
		f.entries[row.key] = p
		f.newer[row.key] = newer
	}, `SELECT j.value,`+readEntryColumns+`,EXISTS(SELECT 1 FROM project_map_entry_history h WHERE h.project_id=e.project_id AND h.entry_id=e.id AND h.revision>e.revision)
		FROM (SELECT value FROM json_each(?)) j CROSS JOIN project_map_entries e ON e.project_id=? AND e.id=j.value`, maxEntryBytes, string(encoded), project)
	return f, err
}

// The accessors below return what the matching single-row readers returned.

func (f importPlanFacts) mapping(from map[string]planned[ImportMapping], key string) (ImportMapping, bool, error) {
	p, ok := from[key]
	if !ok {
		return ImportMapping{SourceKey: key}, false, nil
	}
	return p.value, p.found, p.err
}

func (f importPlanFacts) identity(key string) (string, bool, error) {
	p := f.identities[key]
	return p.value, p.found, p.err
}

func (f importPlanFacts) membership(key string) (string, int64, bool, error) {
	p := f.members[key]
	return p.value.entryID, p.value.revision, p.found, p.err
}

func (f importPlanFacts) initialCapture(key string) (ImportMapping, bool, error) {
	p := f.initials[key]
	return p.value, p.found, p.err
}

func (f importPlanFacts) latestOccurrence(key string) (int64, bool, error) {
	p := f.latest[key]
	return p.value, p.found, p.err
}

// coherentEntry is readCoherentMappedEntry with its first two reads batched.
func (f importPlanFacts) coherentEntry(ctx context.Context, q importIdentityReader, project string, m ImportMapping) (Entry, Revision, error) {
	p, ok := f.entries[m.EntryID]
	if !ok {
		p.err = notFound()
	}
	return coherentMappedEntry(ctx, q, project, m, p.value, p.err, func() (bool, error) { return f.newer[m.EntryID], nil })
}

// refuseExistingCaptureWitnesses refuses the plan when any edited-revision
// witness apply would insert already exists, in one read for every item.
func refuseExistingCaptureWitnesses(ctx context.Context, q importPlanReader, project, source string, pairs [][2]any) error {
	if len(pairs) == 0 {
		return nil
	}
	encoded, err := json.Marshal(pairs)
	if err != nil {
		return err
	}
	var witnessed bool
	if err = q.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM json_each(?) j CROSS JOIN project_map_import_first_captures c
		ON c.project_id=? AND c.source_key=? AND c.item_key=json_extract(j.value,'$[0]') AND c.entry_revision=json_extract(j.value,'$[1]'))`,
		string(encoded), project, source).Scan(&witnessed); err != nil {
		return err
	}
	if witnessed {
		return unavailable()
	}
	return nil
}
