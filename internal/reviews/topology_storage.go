package reviews

import (
	"context"
	"database/sql"
	"errors"
	"sort"

	"github.com/benhook1013/FireController/internal/core"
)

// ReviewTopologySchemaVersion is an additive startup fence. Every writer
// publishing a workspace revision must also publish its topology boundaries.
const ReviewTopologySchemaVersion = 17

// ReviewTopologySchemaSQL is the exact, additive persisted topology layout.
// Its sparse intervals do not pin snapshots that precede the readable floor.
func ReviewTopologySchemaSQL() []string {
	return []string{
		`CREATE TABLE review_topology_claims (
 project_id TEXT NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
 kind TEXT NOT NULL CHECK(kind IN ('head','delivery','all_head')),
 repository_id INTEGER NOT NULL CHECK(typeof(repository_id)='integer' AND ((kind IN ('head','all_head') AND repository_id>0) OR (kind='delivery' AND repository_id=0))),
 ref TEXT NOT NULL CHECK(typeof(ref)='text' AND length(CAST(ref AS BLOB)) BETWEEN 1 AND 255),
 start_revision INTEGER NOT NULL CHECK(typeof(start_revision)='integer' AND start_revision>=1),
 end_revision INTEGER CHECK(end_revision IS NULL OR (typeof(end_revision)='integer' AND end_revision>start_revision)),
 claims INTEGER NOT NULL CHECK(typeof(claims)='integer' AND claims BETWEEN 1 AND 2147483647),
 sum_open_pull_numbers INTEGER NOT NULL CHECK(typeof(sum_open_pull_numbers)='integer' AND sum_open_pull_numbers BETWEEN 0 AND 2305843008139952128 AND sum_open_pull_numbers<=claims*2147483647 AND (kind='head' OR (kind='all_head' AND sum_open_pull_numbers>=claims) OR (kind='delivery' AND sum_open_pull_numbers=0))),
 PRIMARY KEY(project_id,kind,repository_id,ref,start_revision)
);`,
		`CREATE UNIQUE INDEX review_topology_claims_open ON review_topology_claims(project_id,kind,repository_id,ref) WHERE end_revision IS NULL;`,
		`CREATE INDEX review_topology_claims_ended ON review_topology_claims(project_id,end_revision,kind,repository_id,ref,start_revision) WHERE end_revision IS NOT NULL;`,
	}
}

// ReviewTopologyLayout proves the exact table and index definitions and rejects
// extra objects attached to this projection, including executable triggers.
func ReviewTopologyLayout(ctx context.Context, q HistoryQuery, required bool) error {
	definitions := ReviewTopologySchemaSQL()
	expected := map[string]struct{ kind, ddl string }{
		"review_topology_claims":       {"table", definitions[0]},
		"review_topology_claims_open":  {"index", definitions[1]},
		"review_topology_claims_ended": {"index", definitions[2]},
	}
	incompatible := func() error {
		return core.Fail("schema_incompatible", "The retained review topology witness does not match its schema version.", 500)
	}
	rows, err := q.QueryContext(ctx, `SELECT type,name,CASE WHEN length(CAST(sql AS BLOB))<=4096 THEN sql END FROM sqlite_schema
 WHERE lower(name) GLOB 'review_topology_claims*' OR (lower(tbl_name)='review_topology_claims' AND sql IS NOT NULL)`)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var kind, name string
		var ddl sql.NullString
		if err := rows.Scan(&kind, &name, &ddl); err != nil {
			return err
		}
		exact, ok := expected[name]
		if !required || !ok || !ddl.Valid || kind != exact.kind || reviewSchemaDefinition(ddl.String) != reviewSchemaDefinition(exact.ddl) {
			return incompatible()
		}
		delete(expected, name)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if required && len(expected) != 0 {
		return incompatible()
	}
	return nil
}

type reviewTopologyKey struct {
	kind string
	repo int64
	ref  string
}

type reviewTopologyCounts struct{ claims, sum int64 }

const reviewTopologyMaxPull = int64(1<<31 - 1)
const reviewTopologyMaxSum = reviewTopologyMaxPull * (reviewTopologyMaxPull + 1) / 2

func (c reviewTopologyCounts) valid(k reviewTopologyKey) bool {
	return c.claims >= 0 && c.claims <= reviewTopologyMaxPull && c.sum >= 0 && c.sum <= reviewTopologyMaxSum &&
		c.sum <= c.claims*reviewTopologyMaxPull && (k.kind == "head" || k.kind == "all_head" && c.sum >= c.claims || k.kind == "delivery" && c.sum == 0)
}

func (c reviewTopologyCounts) plus(delta reviewTopologyCounts) reviewTopologyCounts {
	return reviewTopologyCounts{c.claims + delta.claims, c.sum + delta.sum}
}

const reviewTopologyVisiblePull = `SELECT v.state,v.metadata_json
 FROM (
  SELECT version_revision,end_revision FROM review_pull_memberships
  WHERE project_id=?1 AND number=?2 AND start_revision<=?3 ORDER BY start_revision DESC LIMIT 1
 ) AS p
 LEFT JOIN review_pull_versions v ON (v.project_id,v.number,v.version_revision)=(?1,?2,p.version_revision)
 WHERE (p.end_revision IS NULL OR p.end_revision>?3)
 AND NOT EXISTS (
  SELECT 1 FROM (
   SELECT end_revision FROM review_retired_memberships
   WHERE project_id=?1 AND number=?2 AND start_revision<=?3 ORDER BY start_revision DESC LIMIT 1
  ) AS retired WHERE retired.end_revision IS NULL OR retired.end_revision>?3
 )`

// readReviewTopologyAuthority reconstructs only one pull and its retirement
// at one revision. Use the newest start even if it has ended; never reseek an
// older interval. The caller proves the predecessor's non-overlap/cutoff.
func readReviewTopologyAuthority(ctx context.Context, q HistoryQuery, project string, pull, revision int64, selected bool, record func(reviewTopologyKey, int64) error) error {
	if pull < 1 || pull > reviewTopologyMaxPull || revision < 1 {
		return historyInconsistent()
	}
	var state, raw sql.NullString
	err := q.QueryRowContext(ctx, reviewTopologyVisiblePull, project, pull, revision).Scan(&state, &raw)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if !state.Valid || !raw.Valid {
		return historyInconsistent()
	}
	if !selected {
		return nil
	}
	// The old queue reader validated selected, non-retired rows even if
	// terminal. Refuse a predecessor not proven by those same metadata rules.
	m, err := ReadPullMetadata(raw.String, state.String)
	if err != nil {
		return err
	}
	if m.Branches == nil {
		return nil
	}
	// Merged, closed and other terminal claims compete with a merged
	// ordering anchor. Keep them separate from active display topology.
	if err := record(reviewTopologyKey{"all_head", m.Branches.HeadRepositoryID, m.Branches.HeadRef}, pull); err != nil {
		return err
	}
	if state.String != "open" && state.String != "unknown" {
		return nil
	}
	representative := int64(0)
	if state.String == "open" {
		representative = pull
	}
	if err := record(reviewTopologyKey{"head", m.Branches.HeadRepositoryID, m.Branches.HeadRef}, representative); err != nil {
		return err
	}
	return record(reviewTopologyKey{"delivery", 0, m.Branches.DeliveryRef}, 0)
}

// linkedTopologyMembers reads the just-published immutable queue once. A
// snapshot linking the prior version reuses the already decoded prior set.
func (w *historySnapshotWrite) linkedTopologyMembers(ctx context.Context, q HistoryQuery, snapshot string) (map[int64]bool, error) {
	var version string
	var raw []byte
	err := q.QueryRowContext(ctx, `SELECT qv.id,CASE WHEN qv.id=?3 THEN NULL ELSE qv.queue_json END
 FROM review_queue_snapshots qs JOIN review_queue_versions qv
 ON (qv.project_id,qv.id)=(qs.project_id,qs.queue_version)
 WHERE (qs.project_id,qs.snapshot_id)=(?1,?2)`, w.project, snapshot, w.priorQueueVersion).Scan(&version, &raw)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, historyInconsistent()
	}
	if err != nil {
		return nil, err
	}
	if w.priorQueueLoaded && version == w.priorQueueVersion {
		return w.priorQueueMembers, nil
	}
	members, err := decodeQueueMembership(version, raw)
	if err != nil {
		return nil, err
	}
	return queueMembershipSet(members), nil
}

func (w *historySnapshotWrite) stageReviewTopology(ctx context.Context, tx *sql.Tx, snapshot string, previousRevision int64, keys []string) error {
	pulls := map[int64]struct{}{}
	for _, key := range keys {
		change := w.pending[key]
		if change.spec.current == historyPullRecord.current || change.spec.current == historyRetiredRecord.current {
			pull, ok := change.keys[0].(int64)
			if !ok {
				return historyInconsistent()
			}
			pulls[pull] = struct{}{}
		}
	}
	if len(pulls) == 0 {
		return nil
	}
	q := w.historyRead(tx)
	current, err := w.linkedTopologyMembers(ctx, q, snapshot)
	if err != nil {
		return err
	}
	changes := []struct {
		revision, sign int64
		members        map[int64]bool
	}{{previousRevision, -1, w.priorQueueMembers}, {w.revision, 1, current}}
	deltas := map[reviewTopologyKey]reviewTopologyCounts{}
	for pull := range pulls {
		for _, change := range changes {
			if change.revision == 0 {
				continue
			}
			if err := readReviewTopologyAuthority(ctx, q, w.project, pull, change.revision, change.members[pull], func(key reviewTopologyKey, num int64) error {
				deltas[key] = deltas[key].plus(reviewTopologyCounts{change.sign, change.sign * num})
				return nil
			}); err != nil {
				return err
			}
		}
	}
	order := make([]reviewTopologyKey, 0, len(deltas))
	for key, delta := range deltas {
		if delta != (reviewTopologyCounts{}) {
			order = append(order, key)
		}
	}
	sort.Slice(order, func(i, j int) bool {
		a, b := order[i], order[j]
		if a.kind != b.kind {
			return a.kind < b.kind
		}
		if a.repo != b.repo {
			return a.repo < b.repo
		}
		return a.ref < b.ref
	})
	for _, key := range order {
		var prior reviewTopologyCounts
		var start int64
		err := w.scan(ctx, tx, `SELECT start_revision,claims,sum_open_pull_numbers FROM review_topology_claims
 WHERE project_id=? AND kind=? AND repository_id=? AND ref=? AND end_revision IS NULL`,
			[]any{w.project, key.kind, key.repo, key.ref}, &start, &prior.claims, &prior.sum)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if err == nil && (start < 1 || start > previousRevision || prior.claims < 1 || !prior.valid(key)) {
			return historyInconsistent()
		}
		next := prior.plus(deltas[key])
		if !next.valid(key) {
			return historyInconsistent()
		}
		if start != 0 {
			closed, err := w.exec(ctx, tx, `UPDATE review_topology_claims SET end_revision=?
 WHERE project_id=? AND kind=? AND repository_id=? AND ref=? AND start_revision=? AND end_revision IS NULL`,
				w.revision, w.project, key.kind, key.repo, key.ref, start)
			if err != nil {
				return err
			}
			if n, err := closed.RowsAffected(); err != nil || n != 1 {
				return historyInconsistent()
			}
		}
		if next.claims != 0 {
			if _, err := w.exec(ctx, tx, `INSERT INTO review_topology_claims VALUES(?,?,?,?,?,NULL,?,?)`,
				w.project, key.kind, key.repo, key.ref, w.revision, next.claims, next.sum); err != nil {
				return err
			}
		}
	}
	return nil
}

const reviewTopologyPage = 128

func readReviewTopologyPage[T any](ctx context.Context, q HistoryQuery, query string, targets func(*T) []any, args ...any) ([]T, error) {
	rows, err := q.QueryContext(ctx, query, append(args, reviewTopologyPage)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	page := make([]T, 0, reviewTopologyPage)
	for rows.Next() {
		var value T
		if err := rows.Scan(targets(&value)...); err != nil {
			return nil, err
		}
		page = append(page, value)
	}
	return page, rows.Err()
}

// Materialize each linked queue version once. Validate selection transitions
// independently of facts and retirement intervals; a reorder changes no set.
// Numeric affinity allows indexed member searches without losing raw equality.
const reviewTopologySelectionBoundariesSQL = `WITH windows AS (
 SELECT project_id,COALESCE((SELECT CAST(value AS INTEGER) FROM metadata WHERE key='` + core.ReviewHistoryFloorPrefix + `'||w.project_id),1) AS floor
 FROM review_workspace w
 ), links AS MATERIALIZED (
 SELECT w.project_id,s.revision,q.queue_version
 FROM windows w CROSS JOIN review_snapshots s ON s.project_id=w.project_id AND s.revision>=w.floor
 LEFT JOIN review_queue_snapshots q ON (q.project_id,q.snapshot_id)=(s.project_id,s.snapshot_id)
 ), ordered_links AS (
 SELECT project_id,revision,queue_version,
 LAG(queue_version) OVER scope AS prior_version,LAG(revision) OVER scope AS prior_revision
 FROM links WINDOW scope AS (PARTITION BY project_id ORDER BY revision)
 ), transitions AS MATERIALIZED (
 SELECT project_id,revision,prior_version,queue_version
 FROM ordered_links WHERE prior_revision IS NOT NULL AND prior_version IS NOT queue_version
 ), pairs AS MATERIALIZED (
 SELECT DISTINCT project_id,prior_version,queue_version FROM transitions
 ), directions AS (
 SELECT project_id,prior_version,queue_version,prior_version AS present_version,queue_version AS absent_version FROM pairs
 UNION ALL
 SELECT project_id,prior_version,queue_version,queue_version,prior_version FROM pairs
 ), referenced_versions AS MATERIALIZED (
 SELECT DISTINCT project_id,queue_version FROM links WHERE queue_version IS NOT NULL
 ), version_members AS MATERIALIZED (
 SELECT ref.project_id,ref.queue_version,CAST(member.value AS NUMERIC) AS lookup_number,member.value AS number
 FROM referenced_versions ref
 CROSS JOIN review_queue_versions v ON (v.project_id,v.id)=(ref.project_id,ref.queue_version)
 CROSS JOIN json_each(v.queue_json) member
 ), version_deltas AS MATERIALIZED (
 SELECT d.project_id,d.prior_version,d.queue_version,m.number
 FROM directions d
 CROSS JOIN version_members m ON (m.project_id,m.queue_version)=(d.project_id,d.present_version)
 WHERE NOT EXISTS (
 SELECT 1 FROM version_members other
 WHERE (other.project_id,other.queue_version,other.lookup_number)=(d.project_id,d.absent_version,m.lookup_number)
 AND other.number=m.number)
 ), selection_boundaries AS (
 SELECT t.project_id,d.number,t.revision FROM transitions t
 CROSS JOIN version_deltas d ON d.project_id=t.project_id
 AND d.prior_version IS t.prior_version AND d.queue_version IS t.queue_version
 )`

const reviewTopologyHistoryEdgesSQL = reviewTopologySelectionBoundariesSQL + `, relevant AS (
 SELECT m.project_id,number,max(start_revision,w.floor) AS lo,end_revision AS hi
 FROM review_pull_memberships m JOIN windows w USING(project_id) WHERE m.end_revision IS NULL OR m.end_revision>w.floor
 UNION ALL
 SELECT m.project_id,number,max(start_revision,w.floor),end_revision
 FROM review_retired_memberships m JOIN windows w USING(project_id) WHERE m.end_revision IS NULL OR m.end_revision>w.floor
 ), boundaries AS (
 SELECT project_id,number,lo AS revision FROM relevant
 UNION SELECT project_id,number,hi FROM relevant WHERE hi IS NOT NULL
 UNION SELECT project_id,number,revision FROM selection_boundaries
 ), slices AS (
 SELECT project_id,number,revision AS lo,
 LEAD(revision) OVER (PARTITION BY project_id,number ORDER BY revision) AS hi
 FROM boundaries
 ), candidates AS MATERIALIZED (
 SELECT s.project_id,s.lo,s.hi,
 json_extract(v.metadata_json,'$.branches.head_repository_id') AS repo,
 json_extract(v.metadata_json,'$.branches.head_ref') AS head,
 json_extract(v.metadata_json,'$.branches.delivery_ref') AS delivery,
 qs.queue_version,s.number,v.state,CASE v.state WHEN 'open' THEN s.number ELSE 0 END AS open_number
 FROM slices s CROSS JOIN review_pull_memberships m
 ON (m.project_id,m.number,m.start_revision)=(s.project_id,s.number,(
 SELECT max(p.start_revision) FROM review_pull_memberships p
 WHERE (p.project_id,p.number)=(s.project_id,s.number) AND p.start_revision<=s.lo))
 CROSS JOIN review_pull_versions v
 ON (v.project_id,v.number,v.version_revision)=(m.project_id,m.number,m.version_revision)
 CROSS JOIN review_snapshots snapshot ON (snapshot.project_id,snapshot.revision)=(s.project_id,s.lo)
 CROSS JOIN review_queue_snapshots qs ON (qs.project_id,qs.snapshot_id)=(snapshot.project_id,snapshot.snapshot_id)
 WHERE (m.end_revision IS NULL OR m.end_revision>s.lo)
 AND NOT EXISTS (
 SELECT 1 FROM review_retired_memberships r WHERE (r.project_id,r.number,r.start_revision)=(s.project_id,s.number,(
 SELECT max(prior.start_revision) FROM review_retired_memberships prior
 WHERE (prior.project_id,prior.number)=(s.project_id,s.number) AND prior.start_revision<=s.lo))
 AND (r.end_revision IS NULL OR r.end_revision>s.lo))
 ), visible AS MATERIALIZED (
 SELECT c.* FROM candidates c WHERE EXISTS (
 SELECT 1 FROM version_members m WHERE (m.project_id,m.queue_version,m.lookup_number)=(c.project_id,c.queue_version,c.number) AND m.number=c.number)
 ), intervals AS (
 SELECT project_id,'all_head' AS kind,repo,head AS ref,lo,hi,1 AS claims,number AS open_sum FROM visible WHERE repo IS NOT NULL
 UNION ALL SELECT project_id,'head',repo,head,lo,hi,1,open_number FROM visible WHERE repo IS NOT NULL AND state IN ('open','unknown')
 UNION ALL SELECT project_id,'delivery',0,delivery,lo,hi,1,0 FROM visible WHERE repo IS NOT NULL AND state IN ('open','unknown')
 UNION ALL
 SELECT c.project_id,c.kind,c.repository_id,c.ref,max(c.start_revision,w.floor),c.end_revision,-c.claims,-c.sum_open_pull_numbers
 FROM review_topology_claims c JOIN windows w USING(project_id) WHERE c.end_revision IS NULL OR c.end_revision>w.floor
 ), edges AS (
 SELECT project_id,kind,repo,ref,lo AS revision,claims,open_sum FROM intervals
 UNION ALL SELECT project_id,kind,repo,ref,hi,-claims,-open_sum FROM intervals WHERE hi IS NOT NULL
 )
 SELECT 1 FROM edges GROUP BY project_id,kind,repo,ref,revision
 HAVING sum(claims)<>0 OR sum(open_sum)<>0 LIMIT 1`

// ValidateReviewTopologyHistory compares retained intervals with independent
// half-open slices derived from pull, retirement and queue selection boundaries.
// Call only after checking the current topology layout; backup also proves
// the independently retained metadata and floors before this validation. This read-only
// maintenance check visits boundaries, not every pull in every snapshot.
func ValidateReviewTopologyHistory(ctx context.Context, db HistoryQuery) error {
	return validateReviewTopologyHistory(ctx, db, reviewTopologyHistoryEdgesSQL)
}

// ValidateStoredSelectionV17TopologyHistory is for verified offline v17
// catalogs only. Stored selection was authoritative before queue linkage.
func ValidateStoredSelectionV17TopologyHistory(ctx context.Context, db HistoryQuery) error {
	var badSelection bool
	if err := db.QueryRowContext(ctx, `SELECT EXISTS(
		SELECT 1 FROM review_pull_versions WHERE typeof(delivery_selected)<>'integer' OR delivery_selected NOT IN (0,1))`).Scan(&badSelection); err != nil {
		return err
	}
	if badSelection {
		return core.Fail("schema_incompatible", "The retained review topology has an incompatible stored selection.", 500)
	}
	return validateReviewTopologyHistory(ctx, db, storedSelectionV17EdgesSQL)
}

func validateReviewTopologyHistory(ctx context.Context, db HistoryQuery, edges string) error {
	for _, query := range []string{
		`SELECT 1 FROM review_topology_claims c LEFT JOIN review_workspace w USING(project_id)
 WHERE w.project_id IS NULL OR c.start_revision>w.revision OR c.end_revision>w.revision LIMIT 1`,
		`SELECT 1 FROM (
 SELECT start_revision,claims,sum_open_pull_numbers,
 LAG(end_revision) OVER scope AS prior_end,LAG(claims) OVER scope AS prior_count,
 LAG(sum_open_pull_numbers) OVER scope AS prior_sum,ROW_NUMBER() OVER scope AS ordinal
 FROM review_topology_claims WINDOW scope AS (PARTITION BY project_id,kind,repository_id,ref ORDER BY start_revision)
 ) WHERE ordinal>1 AND (
 prior_end IS NULL OR prior_end>start_revision
 OR (prior_end=start_revision AND prior_count=claims AND prior_sum=sum_open_pull_numbers)
 ) LIMIT 1`,
		edges,
	} {
		var invalidRow int
		err := db.QueryRowContext(ctx, query).Scan(&invalidRow)
		if errors.Is(err, sql.ErrNoRows) {
			continue
		}
		if err != nil {
			return err
		}
		return core.Fail("schema_incompatible", "The retained review topology does not match pull and retirement history; no changes were applied.", 500)
	}
	return nil
}

// Preserve the predecessor's independent stored-selection interval proof.
const storedSelectionV17EdgesSQL = `WITH windows AS (
 SELECT project_id,COALESCE((SELECT CAST(value AS INTEGER) FROM metadata WHERE key='` + core.ReviewHistoryFloorPrefix + `'||w.project_id),1) AS floor
 FROM review_workspace w
 ), relevant AS (
 SELECT m.project_id,number,max(start_revision,w.floor) AS lo,end_revision AS hi
 FROM review_pull_memberships m JOIN windows w USING(project_id) WHERE m.end_revision IS NULL OR m.end_revision>w.floor
 UNION ALL
 SELECT m.project_id,number,max(start_revision,w.floor),end_revision
 FROM review_retired_memberships m JOIN windows w USING(project_id) WHERE m.end_revision IS NULL OR m.end_revision>w.floor
 ), boundaries AS (
 SELECT project_id,number,lo AS revision FROM relevant
 UNION SELECT project_id,number,hi FROM relevant WHERE hi IS NOT NULL
 ), slices AS (
 SELECT project_id,number,revision AS lo,
 LEAD(revision) OVER (PARTITION BY project_id,number ORDER BY revision) AS hi
 FROM boundaries
 ), visible AS (
 SELECT s.project_id,s.lo,s.hi,
 json_extract(v.metadata_json,'$.branches.head_repository_id') AS repo,
 json_extract(v.metadata_json,'$.branches.head_ref') AS head,
 json_extract(v.metadata_json,'$.branches.delivery_ref') AS delivery,
 s.number,v.state,CASE v.state WHEN 'open' THEN s.number ELSE 0 END AS open_number
 FROM slices s JOIN review_pull_memberships m
 ON (m.project_id,m.number,m.start_revision)=(s.project_id,s.number,(
 SELECT max(p.start_revision) FROM review_pull_memberships p
 WHERE (p.project_id,p.number)=(s.project_id,s.number) AND p.start_revision<=s.lo))
 JOIN review_pull_versions v
 ON (v.project_id,v.number,v.version_revision)=(m.project_id,m.number,m.version_revision)
 WHERE (m.end_revision IS NULL OR m.end_revision>s.lo)
 AND v.delivery_selected=1
 AND NOT EXISTS (
 SELECT 1 FROM review_retired_memberships r WHERE (r.project_id,r.number,r.start_revision)=(s.project_id,s.number,(
 SELECT max(prior.start_revision) FROM review_retired_memberships prior
 WHERE (prior.project_id,prior.number)=(s.project_id,s.number) AND prior.start_revision<=s.lo))
 AND (r.end_revision IS NULL OR r.end_revision>s.lo))
 ), intervals AS (
 SELECT project_id,'all_head' AS kind,repo,head AS ref,lo,hi,1 AS claims,number AS open_sum FROM visible WHERE repo IS NOT NULL
 UNION ALL SELECT project_id,'head',repo,head,lo,hi,1,open_number FROM visible WHERE repo IS NOT NULL AND state IN ('open','unknown')
 UNION ALL SELECT project_id,'delivery',0,delivery,lo,hi,1,0 FROM visible WHERE repo IS NOT NULL AND state IN ('open','unknown')
 UNION ALL
 SELECT c.project_id,c.kind,c.repository_id,c.ref,max(c.start_revision,w.floor),c.end_revision,-c.claims,-c.sum_open_pull_numbers
 FROM review_topology_claims c JOIN windows w USING(project_id) WHERE c.end_revision IS NULL OR c.end_revision>w.floor
 ), edges AS (
 SELECT project_id,kind,repo,ref,lo AS revision,claims,open_sum FROM intervals
 UNION ALL SELECT project_id,kind,repo,ref,hi,-claims,-open_sum FROM intervals WHERE hi IS NOT NULL
 )
 SELECT 1 FROM edges GROUP BY project_id,kind,repo,ref,revision
 HAVING sum(claims)<>0 OR sum(open_sum)<>0 LIMIT 1`
