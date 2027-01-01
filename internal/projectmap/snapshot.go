package projectmap

import (
	"context"
	"database/sql"
	"encoding/json"
	"strconv"
)

func validateEntryHistory(ctx context.Context, tx *sql.Tx, current Entry) error {
	rows, err := tx.QueryContext(ctx, `SELECT `+entryRevisionColumns+` FROM project_map_entry_history WHERE project_id=? AND entry_id=? ORDER BY revision`, maxProjectMapIDBytes, maxEntryStampBytes, maxEntryBytes, current.ProjectID, current.ID)
	if err != nil {
		return err
	}
	defer rows.Close()
	var previous Entry
	var count int64
	for rows.Next() {
		var projectedRevision sql.NullInt64
		var actor, at, raw sql.NullString
		if err = rows.Scan(&projectedRevision, &actor, &at, &raw); err != nil {
			return err
		}
		if !projectedRevision.Valid || !raw.Valid || !actor.Valid || !at.Valid || !validID(actor.String) || len(at.String) > maxEntryStampBytes {
			return unavailable()
		}
		rev := projectedRevision.Int64
		value, err := decodeEntry(raw.String)
		if err != nil {
			return err
		}
		if count == current.Revision || rev != count+1 || value.Revision != rev || value.ProjectID != current.ProjectID || value.ID != current.ID || value.Kind != current.Kind || value.CreatedAt != current.CreatedAt || value.UpdatedAt != at.String {
			return unavailable()
		}
		if rev == 1 && value.CreatedAt != at.String || rev > 1 && (!retainsPhases(editable(previous), editable(value)) || equalEditable(editable(previous), editable(value))) {
			return unavailable()
		}
		previous = value
		count = rev
	}
	if err = rows.Err(); err != nil {
		return err
	}
	a, _ := json.Marshal(previous)
	b, _ := json.Marshal(current)
	if count != current.Revision || string(a) != string(b) {
		return unavailable()
	}
	return nil
}
func validateJobHistory(ctx context.Context, tx *sql.Tx, project, job string) error {
	current, err := readAssociation(ctx, tx, project, job)
	if err != nil {
		return err
	}
	jobRev, err := jobRevision(ctx, tx, project, job)
	if err != nil {
		return err
	}
	rows, err := tx.QueryContext(ctx, `SELECT revision,COALESCE(workstream_id,''),workstream_title,job_revision,actor_id,created_at FROM job_workstream_history WHERE project_id=? AND job_id=? ORDER BY revision`, project, job)
	if err != nil {
		return err
	}
	defer rows.Close()
	var count int64
	var last JobWorkstreamHistory
	for rows.Next() {
		var h JobWorkstreamHistory
		if err = rows.Scan(&h.Revision, &h.WorkstreamID, &h.WorkstreamTitle, &h.JobRevision, &h.ActorID, &h.CreatedAt); err != nil {
			return err
		}
		if count == current.Revision || h.Revision != count+1 || h.JobRevision < 1 || h.JobRevision > jobRev || h.JobRevision < last.JobRevision || !validAssociation(h.WorkstreamID, h.WorkstreamTitle) || !validID(h.ActorID) || !validStamp(h.CreatedAt) {
			return unavailable()
		}
		if h.WorkstreamID != "" {
			e, err := readEntry(ctx, tx, project, h.WorkstreamID)
			if err != nil {
				return unavailable()
			}
			if e.Kind != "workstream" {
				return unavailable()
			}
		}
		if h.Revision == 1 && h.WorkstreamID == "" || h.Revision > 1 && last.WorkstreamID == h.WorkstreamID {
			return unavailable()
		}
		last = h
		count = h.Revision
	}
	if err = rows.Err(); err != nil {
		return err
	}
	if count != current.Revision || last.WorkstreamID != current.WorkstreamID || last.WorkstreamTitle != current.WorkstreamTitle {
		return unavailable()
	}
	return nil
}

// Preserve the strict retained marker spelling while sharing the version
// checks between snapshot sections and import inventory.
func readImportSchemaVersion(ctx context.Context, q mapSchemaReader) (int, error) {
	var raw string
	if err := q.QueryRowContext(ctx, `SELECT value FROM metadata WHERE key='schema:project_map'`).Scan(&raw); err != nil {
		return 0, err
	}
	version, err := strconv.Atoi(raw)
	if err != nil || strconv.Itoa(version) != raw || version < 1 || version > 12 {
		return 0, unavailable()
	}
	return version, nil
}
