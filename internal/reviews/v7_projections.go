package reviews

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"slices"
	"strings"

	"github.com/FireController-FireDevOps/FireController/internal/core"
)

// BuildInstalledV7Projections derives the current review indexes from the
// retained history, inside the single installed v7 cutover transaction.
func BuildInstalledV7Projections(ctx context.Context, tx *sql.Tx) error {
	for _, build := range []func(context.Context, *sql.Tx) error{
		rebuildInstalledV7ActiveQueue, backfillReviewSizeCompletion, backfillReviewTopology, backfillRunOrderBasis,
	} {
		if err := build(ctx, tx); err != nil {
			return err
		}
	}
	return nil
}

const v7ActiveQueueRestartPrefix = "review_active_queue:v7_restart:"

func rebuildInstalledV7ActiveQueue(ctx context.Context, tx *sql.Tx) error {
	eligible, err := activeQueueProjectionReadPairsSQL(ctx, tx, false)
	if err != nil {
		return err
	}
	return walkReadableProjectionSnapshots(ctx, tx, func(project, snapshot string) error {
		pairs, version, err := readActiveQueueProjectionVersion(ctx, tx, project, snapshot, eligible)
		if err != nil {
			return err
		}
		var prior string
		if err := tx.QueryRowContext(ctx, `SELECT version_id FROM review_active_queue_snapshots
 WHERE project_id=? AND snapshot_id=?`, project, snapshot).Scan(&prior); err != nil {
			return err
		}
		if prior == version {
			return nil
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM review_active_queue_snapshots
 WHERE project_id=? AND snapshot_id=?`, project, snapshot); err != nil {
			return err
		}
		if err := stageActiveQueueTree(ctx, tx, project, snapshot, version, pairs); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE review_active_queue_versions SET gc_pending=1
 WHERE project_id=?1 AND id=?2 AND NOT EXISTS (
 SELECT 1 FROM review_active_queue_snapshots WHERE project_id=?1 AND version_id=?2)`, project, prior); err != nil {
			return err
		}
		// The old position identifies a different paging boundary on this
		// snapshot. A new counted cursor uses the rebuilt positions.
		_, err = tx.ExecContext(ctx, "INSERT INTO metadata(key,value) VALUES (?,'1')", v7ActiveQueueRestartPrefix+project+":"+snapshot)
		return err
	})
}

const reviewSizeBackfillPage = 128

// Keep the retained-history scratch work on the database volume. The fixed
// names are absent from the supported catalog, and the cutover transaction
// drops these tables before validating or publishing the rebuilt catalog.
func backfillReviewSizeCompletion(ctx context.Context, conn *sql.Tx) error {
	if _, err := conn.ExecContext(ctx, `CREATE TABLE main.fcd_review_size_edges (
 project_id TEXT NOT NULL,pull INTEGER NOT NULL,revision INTEGER NOT NULL,owners INTEGER NOT NULL,runs INTEGER NOT NULL,
 PRIMARY KEY(project_id,pull,revision)
) WITHOUT ROWID`); err != nil {
		return err
	}
	for _, runs := range []bool{false, true} {
		if err := stageReviewSizeBackfillEdges(ctx, conn, runs); err != nil {
			return err
		}
	}
	if err := consumeReviewSizeBackfillEdges(ctx, conn); err != nil {
		return err
	}
	_, err := conn.ExecContext(ctx, `DROP TABLE main.fcd_review_size_edges`)
	return err
}

func stageReviewSizeBackfillEdges(ctx context.Context, conn *sql.Tx, runs bool) error {
	table, id, pull, join, eligible := "review_pull_memberships", "number", "m.number", "", "1"
	if runs {
		table, id, pull = "review_run_memberships", "id", "m.pull_number"
		join = " LEFT JOIN review_run_versions v ON (v.project_id,v.id,v.version_revision,v.pull_number)=(m.project_id,m.id,m.version_revision,m.pull_number)"
		eligible = "v.outcome='completed' AND v.complete=1 AND v.attributable=1"
	}
	order := "project_id," + id + ",start_revision"
	query := `SELECT m.project_id,m.` + id + "," + pull + `,m.start_revision,m.end_revision,
 COALESCE((SELECT CAST(value AS INTEGER) FROM metadata WHERE key='` + core.ReviewHistoryFloorPrefix + `'||m.project_id),1),` + eligible +
		" FROM (SELECT * FROM " + table + " %s ORDER BY " + order + " LIMIT ?) m" + join +
		" ORDER BY m.project_id,m." + id + ",m.start_revision"
	type member struct {
		project            string
		key                any
		pull, start, floor int64
		end                sql.NullInt64
		eligible           sql.NullBool
	}
	var tail member
	advance := `INSERT INTO main.fcd_review_size_edges VALUES(?,?,?,?,?)
 ON CONFLICT(project_id,pull,revision) DO UPDATE SET owners=owners+excluded.owners,runs=runs+excluded.runs`
	for {
		where := ""
		args := []any{reviewSizeBackfillPage}
		if tail.key != nil {
			where = "WHERE (" + order + ")>(?,?,?)"
			args = []any{tail.project, tail.key, tail.start, reviewSizeBackfillPage}
		}
		rows, err := conn.QueryContext(ctx, strings.Replace(query, "%s", where, 1), args...)
		if err != nil {
			return err
		}
		page := make([]member, 0, reviewSizeBackfillPage)
		for rows.Next() {
			var m member
			if err := rows.Scan(&m.project, &m.key, &m.pull, &m.start, &m.end, &m.floor, &m.eligible); err != nil {
				rows.Close()
				return err
			}
			page = append(page, m)
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			return err
		}
		for _, m := range page {
			tail = m
			if !m.eligible.Valid {
				return historyInconsistent()
			}
			if !m.eligible.Bool || m.end.Valid && m.end.Int64 <= m.floor {
				continue
			}
			var ownerDelta, runDelta int64
			if runs {
				runDelta = 1
			} else {
				ownerDelta = 1
			}
			if _, err := conn.ExecContext(ctx, advance, m.project, m.pull, max(m.start, m.floor), ownerDelta, runDelta); err != nil {
				return err
			}
			if m.end.Valid {
				if _, err := conn.ExecContext(ctx, advance, m.project, m.pull, m.end.Int64, -ownerDelta, -runDelta); err != nil {
					return err
				}
			}
		}
		if len(page) < reviewSizeBackfillPage {
			return nil
		}
	}
}

func consumeReviewSizeBackfillEdges(ctx context.Context, conn *sql.Tx) error {
	type boundary struct {
		project                      string
		pull, revision, owners, runs int64
	}
	var tail, state boundary
	var start int64
	emit := func(end any) error {
		_, err := conn.ExecContext(ctx, `INSERT INTO review_size_completions VALUES(?,?,?,?,?)`, state.project, state.pull, start, end, state.runs)
		return err
	}
	for {
		rows, err := conn.QueryContext(ctx, `SELECT project_id,pull,revision,owners,runs FROM main.fcd_review_size_edges
 WHERE (project_id,pull,revision)>(?,?,?) ORDER BY project_id,pull,revision LIMIT ?`,
			tail.project, tail.pull, tail.revision, reviewSizeBackfillPage)
		if err != nil {
			return err
		}
		page := make([]boundary, 0, reviewSizeBackfillPage)
		for rows.Next() {
			var b boundary
			if err := rows.Scan(&b.project, &b.pull, &b.revision, &b.owners, &b.runs); err != nil {
				rows.Close()
				return err
			}
			page = append(page, b)
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			return err
		}
		for _, b := range page {
			tail = b
			if state.project != b.project || state.pull != b.pull {
				if state.owners == 1 {
					if err := emit(nil); err != nil {
						return err
					}
				}
				state, start = boundary{project: b.project, pull: b.pull}, 0
			}
			owners, runs := state.owners+b.owners, state.runs+b.runs
			if owners < 0 || owners > 1 || runs < 0 || owners == 0 && runs != 0 {
				return historyInconsistent()
			}
			if b.owners == 0 && b.runs == 0 {
				continue // A body/version change without a count or visibility change.
			}
			if state.owners == 1 {
				if err := emit(b.revision); err != nil {
					return err
				}
			}
			state.owners, state.runs, start = owners, runs, b.revision
		}
		if len(page) < reviewSizeBackfillPage {
			break
		}
	}
	if state.owners == 1 {
		return emit(nil)
	}
	return nil
}

func backfillReviewTopology(ctx context.Context, conn *sql.Tx) error {
	for _, statement := range []string{
		`CREATE TABLE main.fcd_topology_points(
 project TEXT NOT NULL, pull INTEGER NOT NULL CHECK(typeof(pull)='integer' AND pull BETWEEN 1 AND 2147483647),
 revision INTEGER NOT NULL CHECK(typeof(revision)='integer' AND revision>=1),
 floor INTEGER NOT NULL CHECK(typeof(floor)='integer' AND floor>=1),
 PRIMARY KEY(project,pull,revision)
) WITHOUT ROWID`,
		`CREATE TABLE main.fcd_topology_edges(
 project TEXT NOT NULL, kind TEXT NOT NULL, repo INTEGER NOT NULL, ref TEXT NOT NULL, revision INTEGER NOT NULL, claims INTEGER NOT NULL, sum_open INTEGER NOT NULL,
 PRIMARY KEY(project,kind,repo,ref,revision)
) WITHOUT ROWID`,
	} {
		if _, err := conn.ExecContext(ctx, statement); err != nil {
			return err
		}
	}
	floor := `COALESCE((SELECT CAST(value AS INTEGER) FROM metadata WHERE key='` + core.ReviewHistoryFloorPrefix + `'||m.project_id),1)`
	for _, table := range []string{"review_pull_memberships", "review_retired_memberships"} {
		// The canonical history and existing floors were checked before this
		// migration. The SELECT's table names and boundary expressions are fixed.
		for _, boundary := range []string{"max(m.start_revision," + floor + ")", "m.end_revision"} {
			if _, err := conn.ExecContext(ctx, `INSERT INTO main.fcd_topology_points
 SELECT m.project_id,m.number,`+boundary+`,`+floor+`
 FROM `+table+` m WHERE (m.end_revision IS NULL OR m.end_revision>`+floor+`) AND `+boundary+` IS NOT NULL
 ON CONFLICT(project,pull,revision) DO NOTHING`); err != nil {
				return err
			}
		}
	}
	if _, err := conn.ExecContext(ctx, reviewTopologySelectionBoundariesSQL+`
 INSERT INTO main.fcd_topology_points
 SELECT b.project_id,b.number,b.revision,w.floor
 FROM selection_boundaries b JOIN windows w USING(project_id) WHERE b.revision>=w.floor
 ON CONFLICT(project,pull,revision) DO NOTHING`); err != nil {
		return err
	}
	if err := stageReviewTopologyBackfill(ctx, conn); err != nil {
		return err
	}
	if err := publishReviewTopologyBackfill(ctx, conn); err != nil {
		return err
	}
	for _, name := range []string{"fcd_topology_edges", "fcd_topology_points"} {
		if _, err := conn.ExecContext(ctx, "DROP TABLE main."+name); err != nil {
			return err
		}
	}
	return nil
}

func stageReviewTopologyBackfill(ctx context.Context, conn *sql.Tx) error {
	type point struct {
		project               string
		pull, revision, floor int64
	}
	var tail point
	for {
		page, err := readReviewTopologyPage(ctx, conn, `SELECT project,pull,revision,floor FROM main.fcd_topology_points
 WHERE (project,pull,revision)>(?,?,?) ORDER BY project,pull,revision LIMIT ?`, func(p *point) []any {
			return []any{&p.project, &p.pull, &p.revision, &p.floor}
		}, tail.project, tail.pull, tail.revision)
		if err != nil {
			return err
		}
		for _, p := range page {
			tail = p
			for _, change := range []struct{ revision, sign int64 }{{p.revision - 1, -1}, {p.revision, 1}} {
				if change.revision < p.floor {
					continue
				}
				var selected bool
				if err := conn.QueryRowContext(ctx, "SELECT "+deliverySelectedAtRevision, p.project, p.pull, change.revision).Scan(&selected); err != nil {
					return err
				}
				if err := readReviewTopologyAuthority(ctx, conn, p.project, p.pull, change.revision, selected, func(key reviewTopologyKey, num int64) error {
					_, err := conn.ExecContext(ctx, `INSERT INTO main.fcd_topology_edges VALUES(?,?,?,?,?,?,?)
 ON CONFLICT(project,kind,repo,ref,revision) DO UPDATE SET claims=claims+excluded.claims,sum_open=sum_open+excluded.sum_open`,
						p.project, key.kind, key.repo, key.ref, p.revision, change.sign, change.sign*num)
					return err
				}); err != nil {
					return err
				}
			}
		}
		if len(page) < reviewTopologyPage {
			return nil
		}
	}
}

func publishReviewTopologyBackfill(ctx context.Context, conn *sql.Tx) error {
	type boundary struct {
		project string
		key     reviewTopologyKey
		rev     int64
		delta   reviewTopologyCounts
	}
	var tail, active boundary
	var values reviewTopologyCounts
	emit := func(end any) error {
		_, err := conn.ExecContext(ctx, `INSERT INTO review_topology_claims VALUES(?,?,?,?,?,?,?,?)`,
			active.project, active.key.kind, active.key.repo, active.key.ref, active.rev, end, values.claims, values.sum)
		return err
	}
	for {
		page, err := readReviewTopologyPage(ctx, conn, `SELECT project,kind,repo,ref,revision,claims,sum_open FROM main.fcd_topology_edges
 WHERE (project,kind,repo,ref,revision)>(?,?,?,?,?) ORDER BY project,kind,repo,ref,revision LIMIT ?`, func(b *boundary) []any {
			return []any{&b.project, &b.key.kind, &b.key.repo, &b.key.ref, &b.rev, &b.delta.claims, &b.delta.sum}
		}, tail.project, tail.key.kind, tail.key.repo, tail.key.ref, tail.rev)
		if err != nil {
			return err
		}
		for _, b := range page {
			tail = b
			same := active.project == b.project && active.key == b.key
			if !same || b.delta != (reviewTopologyCounts{}) {
				if values.claims != 0 {
					var end any
					if same {
						end = b.rev
					}
					if err := emit(end); err != nil {
						return err
					}
				}
				if !same {
					values = reviewTopologyCounts{}
				}
				values = values.plus(b.delta)
				if !values.valid(b.key) {
					return historyInconsistent()
				}
				active = b
			}
		}
		if len(page) < reviewTopologyPage {
			break
		}
	}
	if values.claims != 0 {
		return emit(nil)
	}
	return nil
}

func backfillRunOrderBasis(ctx context.Context, q *sql.Tx) error {
	type identity struct{ project, id string }
	var after identity
	for {
		rows, err := q.QueryContext(ctx, `SELECT project_id,id FROM review_current_runs
 WHERE (project_id,id)>(?,?) ORDER BY project_id,id LIMIT 128`, after.project, after.id)
		if err != nil {
			return err
		}
		page := make([]identity, 0, 128)
		for rows.Next() {
			var entry identity
			if err = rows.Scan(&entry.project, &entry.id); err != nil {
				break
			}
			page = append(page, entry)
		}
		if err == nil {
			err = rows.Err()
		}
		rows.Close()
		if err != nil {
			return err
		}
		for _, entry := range page {
			if err := syncDeliveryWorker(ctx, q, entry.project, entry.id); err != nil {
				return err
			}
			after = entry
		}
		if len(page) < 128 {
			break
		}
	}
	return ValidateRunOrderBasis(ctx, q)
}

// ProveInstalledV7RetirementOwners records ownership before the table rebuild.
// The predecessor's source label is caller-controlled. A Delivery receipt names
// the exact snapshot. An execution removal requires its exact request digest
// and the preceding configuration change to establish provenance.
func ProveInstalledV7RetirementOwners(ctx context.Context, tx *sql.Tx) error {
	if _, err := tx.ExecContext(ctx, `CREATE TEMP TABLE v7_retirement_owners (
		project_id TEXT NOT NULL, number INTEGER NOT NULL, version_revision INTEGER NOT NULL,
		delivery_owned INTEGER NOT NULL, PRIMARY KEY(project_id,number,version_revision)
	)`); err != nil {
		return err
	}
	rows, err := tx.QueryContext(ctx, `WITH delivery_receipts AS MATERIALIZED (
		SELECT project_id,principal_id,operation,json_extract(response_json,'$.id') AS snapshot,
			json_extract(response_json,'$.revision') AS revision
		FROM receipts WHERE target='workspace' AND json_valid(response_json)
			AND (operation='reviews.queue.edit' AND json_extract(response_json,'$.outcome')='queue_edited'
				OR operation='reviews.observe' AND json_extract(response_json,'$.outcome')='observed')
	)
	SELECT v.project_id,v.number,v.version_revision,v.reason,s.repository_id,s.source,s.payload_sha256,
		COALESCE((SELECT d.operation FROM delivery_receipts d WHERE
			(d.project_id,d.principal_id,d.snapshot,d.revision)=(s.project_id,e.actor_id,s.snapshot_id,s.revision) LIMIT 1),''),
		(SELECT m.version_revision FROM review_retired_memberships m
			WHERE (m.project_id,m.number)=(v.project_id,v.number) AND m.start_revision<v.version_revision
			AND (m.end_revision IS NULL OR m.end_revision>=v.version_revision)
			ORDER BY m.start_revision DESC LIMIT 1),
		COALESCE(prior.id,''),COALESCE(prior.queue_json,''),COALESCE(next.id,''),COALESCE(next.queue_json,'')
	FROM review_retired_versions v JOIN review_snapshots s
		ON (s.project_id,s.revision)=(v.project_id,v.version_revision)
	LEFT JOIN events e ON (e.project_id,e.resource_id,e.revision,e.event_type)
		=(s.project_id,s.snapshot_id,s.revision,'review.observed')
	LEFT JOIN events configured ON configured.sequence=e.sequence-1
		AND (configured.project_id,configured.resource_id,configured.actor_id,configured.event_type)
		=(e.project_id,e.project_id,e.actor_id,'reviews.configured')
		AND json_type(e.payload_json,'$.queue_edited')='true'
	LEFT JOIN review_execution_config old_config
		ON (old_config.project_id,old_config.revision)=(s.project_id,configured.revision-1)
	LEFT JOIN review_execution_config new_config
		ON (new_config.project_id,new_config.revision)=(s.project_id,configured.revision)
	LEFT JOIN review_queue_versions prior
		ON (prior.project_id,prior.id)=(s.project_id,json_extract(old_config.body_json,'$.queue'))
	LEFT JOIN review_queue_versions next
		ON (next.project_id,next.id)=(s.project_id,json_extract(new_config.body_json,'$.queue'))
	ORDER BY v.project_id,v.number,v.version_revision`)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var project, reason, source, digest, deliveryReceipt, beforeID, before, afterID, after string
		var number, revision, repository int64
		var priorVersion sql.NullInt64
		if err := rows.Scan(&project, &number, &revision, &reason, &repository, &source, &digest, &deliveryReceipt, &priorVersion, &beforeID, &before, &afterID, &after); err != nil {
			return err
		}
		delivery := deliveryReceipt != ""
		if deliveryReceipt == "reviews.observe" && priorVersion.Valid {
			if err := tx.QueryRowContext(ctx, `SELECT delivery_owned FROM temp.v7_retirement_owners
			 WHERE (project_id,number,version_revision)=(?,?,?)`, project, number, priorVersion.Int64).Scan(&delivery); err != nil {
				return err
			}
		}
		if deliveryReceipt == "" && !provenInstalledV7ExecutionRetirement(number, revision, repository, reason, source, digest, beforeID, before, afterID, after) {
			return core.Fail("schema_unsupported", "A retained v7 review retirement has no provable Delivery or execution owner.", 500)
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO temp.v7_retirement_owners VALUES(?,?,?,?)`, project, number, revision, delivery); err != nil {
			return err
		}
	}
	return rows.Err()
}

func provenInstalledV7ExecutionRetirement(number, revision, repository int64, reason, source, digest, beforeID, before, afterID, after string) bool {
	if source != "execution-queue-removal" || before == "" || after == "" {
		return false
	}
	oldQueue, err := decodeQueueMembership(beforeID, []byte(before))
	if err != nil {
		return false
	}
	newQueue, err := decodeQueueMembership(afterID, []byte(after))
	at := slices.Index(oldQueue, number)
	if err != nil || at < 0 || !slices.Equal(slices.Delete(oldQueue, at, at+1), newQueue) {
		return false
	}
	previous := revision - 1
	request := QueueEditRequest{
		ExpectedRevision: &previous, RepositoryID: repository, Source: source,
		Queue: []QueuePullInput{}, Retired: []RetiredPull{{Number: number, Reason: reason}},
	}
	body, err := json.Marshal(request)
	sum := sha256.Sum256(body)
	return err == nil && hex.EncodeToString(sum[:]) == digest
}
