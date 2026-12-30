package reviews

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/FireController-FireDevOps/FireController/internal/core"
)

// sharedPullTextMin is the shortest summary worth sharing. Shorter ones, such
// as an empty list, stay in their version.
const sharedPullTextMin = 64

// storePullText returns the ID of the project's one copy of body, adding it if
// it is new.
func storePullText(ctx context.Context, tx HistoryQuery, project, body string) (int64, error) {
	digest := sha256.Sum256([]byte(body))
	var id int64
	var stored string
	err := tx.QueryRowContext(ctx, `SELECT id,body FROM review_pull_texts WHERE project_id=? AND digest=?`, project, digest[:]).Scan(&id, &stored)
	if errors.Is(err, sql.ErrNoRows) {
		err = tx.QueryRowContext(ctx, `INSERT INTO review_pull_texts(project_id,digest,body) VALUES(?,?,?) RETURNING id`, project, digest[:], body).Scan(&id)
		return id, err
	}
	if err == nil && stored != body {
		return 0, historyInconsistent()
	}
	return id, err
}

// PullTextsBackfill moves the summaries of versions written before
// review_pull_texts existed. Readers accept both places, version by version.
func PullTextsBackfill() core.Backfill {
	return core.Backfill{Name: core.ReviewPullTextsBackfill, BatchSize: 200, Batch: sharePullTexts}
}

type pullVersionKey struct {
	project          string
	number, revision int64
}

// cursor sorts bytewise in primary key order: a space sorts before every
// character of a project ID, and the numbers have a fixed width.
func (k pullVersionKey) cursor() string {
	return fmt.Sprintf("%s %010d %019d", k.project, k.number, k.revision)
}

func parsePullVersionCursor(cursor string) (pullVersionKey, error) {
	if cursor == "" {
		return pullVersionKey{}, nil
	}
	parts := strings.Split(cursor, " ")
	if len(parts) != 3 {
		return pullVersionKey{}, historyInconsistent()
	}
	number, err := strconv.ParseInt(parts[1], 10, 64)
	if err != nil {
		return pullVersionKey{}, historyInconsistent()
	}
	revision, err := strconv.ParseInt(parts[2], 10, 64)
	if err != nil {
		return pullVersionKey{}, historyInconsistent()
	}
	return pullVersionKey{parts[0], number, revision}, nil
}

// SQLite never merges the pages of rows an UPDATE made smaller, so that would
// free nothing. Replacing the row deletes it and adds it at the end of the
// table, which empties the old pages.
const movePullVersionSQL = `INSERT OR REPLACE INTO review_pull_versions(project_id,number,version_revision,title,state,head_sha,base_ref,base_sha,ci_state,mergeability,complete,run_count,attempt_count,metadata_json,recent_runs_json,latest_attempts_json,recent_runs_text,latest_attempts_text)
 SELECT project_id,number,version_revision,title,state,head_sha,base_ref,base_sha,ci_state,mergeability,complete,run_count,attempt_count,metadata_json,?,?,?,?
 FROM review_pull_versions WHERE project_id=? AND number=? AND version_revision=?`

func sharePullTexts(ctx context.Context, tx *sql.Tx, after string, limit int) (string, int, bool, error) {
	from, err := parsePullVersionCursor(after)
	if err != nil {
		return "", 0, false, err
	}
	type row struct {
		pullVersionKey
		texts [2]string
		ids   [2]sql.NullInt64
	}
	rows, err := tx.QueryContext(ctx, `SELECT project_id,number,version_revision,recent_runs_json,latest_attempts_json,recent_runs_text,latest_attempts_text
 FROM review_pull_versions WHERE (project_id,number,version_revision)>(?,?,?) ORDER BY project_id,number,version_revision LIMIT ?`, from.project, from.number, from.revision, limit)
	if err != nil {
		return "", 0, false, err
	}
	defer rows.Close()
	var batch []row
	for rows.Next() {
		var r row
		if err := rows.Scan(&r.project, &r.number, &r.revision, &r.texts[0], &r.texts[1], &r.ids[0], &r.ids[1]); err != nil {
			return "", 0, false, err
		}
		batch = append(batch, r)
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return "", 0, false, err
	}
	for _, r := range batch {
		changed := false
		for i, text := range r.texts {
			if r.ids[i].Valid || len(text) < sharedPullTextMin {
				continue
			}
			id, err := storePullText(ctx, tx, r.project, text)
			if err != nil {
				return "", 0, false, err
			}
			r.texts[i], r.ids[i], changed = "", sql.NullInt64{Int64: id, Valid: true}, true
		}
		if !changed {
			continue
		}
		if _, err := tx.ExecContext(ctx, movePullVersionSQL, r.texts[0], r.texts[1], r.ids[0], r.ids[1], r.project, r.number, r.revision); err != nil {
			return "", 0, false, err
		}
	}
	last := after
	if len(batch) > 0 {
		last = batch[len(batch)-1].cursor()
	}
	return last, len(batch), len(batch) < limit, nil
}

// ValidatePullTexts checks that every shared text is intact, and that a version
// uses only texts of its own project and keeps no second copy.
func ValidatePullTexts(ctx context.Context, q HistoryQuery) error {
	for column, text := range historyPullFactsRecord.texts {
		var found int
		err := q.QueryRowContext(ctx, `SELECT 1 FROM review_pull_versions v LEFT JOIN review_pull_texts t ON t.id=v.`+text+`
 WHERE v.`+text+` IS NOT NULL AND (t.project_id IS NOT v.project_id OR v.`+column+`<>'') LIMIT 1`).Scan(&found)
		if err == nil {
			return historyInconsistent()
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return err
		}
	}
	rows, err := q.QueryContext(ctx, `SELECT digest,body FROM review_pull_texts`)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var digest []byte
		var body sql.RawBytes
		if err := rows.Scan(&digest, &body); err != nil {
			return err
		}
		if sum := sha256.Sum256(body); string(sum[:]) != string(digest) {
			return historyInconsistent()
		}
	}
	return rows.Err()
}
