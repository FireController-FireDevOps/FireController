package search

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/apiroutes"
	"github.com/FireController-FireDevOps/FireController/internal/core"
)

// Kinds are the record kinds a search covers, in the order results list them.
var Kinds = []string{"job", "note", "finding"}

const (
	defaultLimit = 20
	overviewSize = 5
	maxOffset    = 1000
	queryTimeout = 2 * time.Second
	// Overread only a bounded number of ranked owners to replace stale matches.
	staleLookahead = 100
	// Bound candidate metadata retained between the index read and authorized read.
	// A broader result fails explicitly rather than dropping alternate matches.
	maxCandidates = 10_000
)

// Counts are the matches of each kind in the whole project.
type Counts struct {
	Job     int64 `json:"job"`
	Note    int64 `json:"note"`
	Finding int64 `json:"finding"`
}

// Results is one page of a kind, or with no kind the best few of each.
type Results struct {
	ProjectID string `json:"project_id"`
	Query     string `json:"query"`
	Kind      string `json:"kind,omitempty"`
	Counts    Counts `json:"counts"`
	Items     []Item `json:"items"`
	Cursor    string `json:"cursor,omitempty"`
	HasMore   bool   `json:"has_more"`
	// Indexing is set until the opened generation completes its first comparison,
	// including after reopening a previously built index, so matches may be missing.
	Indexing bool `json:"indexing,omitempty"`
}

type hit struct {
	kind, owner, source, key string
	part, revision, place    int64
}

// Count all matching owners, but rank only the bounded prefix needed in each
// kind. Count-only representatives and singleton owners can use the grouped
// source directly; only selected owners with multiple matches need the
// alternate-document join. Check the requested page's full candidate budget
// before that join; optional lookahead may use only the remaining budget and
// must keep a contiguous prefix of complete owner groups in each kind.
const hitsSQL = `WITH matched AS MATERIALIZED (SELECT d.kind,d.owner,d.part,d.source_id,d.id,bm25({{words}},5.0,1.0,8.0) AS score FROM {{words}} CROSS JOIN docs d ON d.id={{words}}.rowid WHERE {{words}} MATCH ?1 AND d.project=?2),
grouped AS MATERIALIZED (
SELECT kind,owner,part,source_id,id,score,1 AS candidates FROM matched WHERE kind IN ('note','finding')
UNION ALL SELECT kind,owner,part,source_id,id,score,candidates FROM (
  SELECT matched.*,row_number() OVER owner_docs AS representative,count(*) OVER owner_docs AS candidates FROM matched WHERE kind NOT IN ('note','finding')
  WINDOW owner_docs AS (PARTITION BY kind,owner,part ORDER BY score,id DESC ROWS BETWEEN UNBOUNDED PRECEDING AND UNBOUNDED FOLLOWING)
) WHERE representative=1),
totals AS MATERIALIZED (SELECT sum(kind='job') AS jobs,sum(kind='note') AS notes,sum(kind='finding') AS findings FROM grouped),
top AS (
SELECT * FROM (SELECT * FROM grouped WHERE kind='job' ORDER BY score,id DESC LIMIT CASE WHEN ?3='' OR ?3='job' THEN ?5 ELSE 1 END)
UNION ALL SELECT * FROM (SELECT * FROM grouped WHERE kind='note' ORDER BY score,id DESC LIMIT CASE WHEN ?3='' OR ?3='note' THEN ?5 ELSE 1 END)
UNION ALL SELECT * FROM (SELECT * FROM grouped WHERE kind='finding' ORDER BY score,id DESC LIMIT CASE WHEN ?3='' OR ?3='finding' THEN ?5 ELSE 1 END)),
ranked AS (SELECT top.*,row_number() OVER (PARTITION BY kind ORDER BY score,id DESC) AS place,CASE kind WHEN 'job' THEN jobs WHEN 'note' THEN notes ELSE findings END AS total FROM top CROSS JOIN totals),
selected AS MATERIALIZED (SELECT *,((?3='' OR kind=?3) AND place>?4 AND place<=?5) AS in_page FROM ranked WHERE place=1 OR (?3='' OR kind=?3) AND place>?4 AND place<=?5),
budget AS MATERIALIZED (SELECT coalesce(sum(CASE WHEN in_page AND place<=?7 THEN candidates ELSE 0 END),0) AS candidates FROM selected),
budgeted AS MATERIALIZED (SELECT *,sum(CASE WHEN in_page THEN candidates ELSE 0 END) OVER (ORDER BY place,kind ROWS UNBOUNDED PRECEDING) AS used FROM selected),
results AS (SELECT r.kind,r.owner,r.part,r.place,r.total,s.source,s.key,s.revision,0 AS alternate,r.score,r.id
FROM budget b CROSS JOIN budgeted r CROSS JOIN sources s ON s.id=r.source_id WHERE b.candidates<=?6 AND (NOT r.in_page OR (r.used<=?6 AND r.candidates=1))
UNION ALL SELECT r.kind,r.owner,r.part,r.place,r.total,s.source,s.key,s.revision,CASE WHEN m.id=r.id THEN 0 ELSE 1 END,m.score,m.id
FROM budget b CROSS JOIN budgeted r CROSS JOIN matched m ON m.kind=r.kind AND m.owner=r.owner AND m.part=r.part CROSS JOIN sources s ON s.id=m.source_id WHERE b.candidates<=?6 AND r.used<=?6 AND r.in_page AND r.candidates>1
UNION ALL SELECT '', '', 0, 0, 0, '', '', 0, 0, 0, 0 FROM budget WHERE candidates>?6)
SELECT kind,owner,part,place,total,source,key,revision FROM results ORDER BY kind,place,alternate,score,id DESC`

// Notes and findings have one indexed document per owner/part, enforced by
// the disposable index schema. Their requested-kind page can rank directly
// without grouping or scoring other kinds. Counts still include all matches
// in the same project snapshot, and BM25 uses the same project-wide corpus.
const singletonHitsSQL = `WITH matched AS MATERIALIZED (SELECT d.kind,d.owner,d.part,d.source_id,d.id,CASE WHEN d.kind=?3 THEN bm25({{words}},5.0,1.0,8.0) ELSE 0 END AS score FROM {{words}} CROSS JOIN docs d ON d.id={{words}}.rowid WHERE {{words}} MATCH ?1 AND d.project=?2),
totals AS MATERIALIZED (SELECT count(DISTINCT CASE WHEN kind='job' THEN owner END) AS jobs,coalesce(sum(kind='note'),0) AS notes,coalesce(sum(kind='finding'),0) AS findings FROM matched),
top AS MATERIALIZED (SELECT * FROM matched WHERE kind=?3 ORDER BY score,id DESC LIMIT ?5),
ranked AS (SELECT *,row_number() OVER (ORDER BY score,id DESC) AS place FROM top),
budget AS MATERIALIZED (SELECT count(*) AS candidates FROM top LIMIT 1),
results AS (SELECT r.kind,r.owner,r.part,r.place,CASE r.kind WHEN 'note' THEN t.notes ELSE t.findings END AS total,s.source,s.key,s.revision FROM ranked r CROSS JOIN totals t CROSS JOIN budget b CROSS JOIN sources s ON s.id=r.source_id WHERE r.place>?4 AND max(b.candidates-?4,0)<=?6
UNION ALL SELECT 'job','',0,0,jobs,'','',0 FROM totals CROSS JOIN budget WHERE jobs>0 AND max(candidates-?4,0)<=?6
UNION ALL SELECT 'note','',0,0,notes,'','',0 FROM totals CROSS JOIN budget WHERE notes>0 AND max(candidates-?4,0)<=?6
UNION ALL SELECT 'finding','',0,0,findings,'','',0 FROM totals CROSS JOIN budget WHERE findings>0 AND max(candidates-?4,0)<=?6
UNION ALL SELECT '', '', 0, 0, 0, '', '', 0 FROM budget WHERE max(candidates-?4,0)>?6)
SELECT * FROM results ORDER BY kind,place`

func validation(message string) error {
	return core.Fail("validation_failed", message, http.StatusBadRequest)
}

// A rank offset is meaningful only in the exact index snapshot that issued it.
type rankPage struct{ expected, current string }

var errRankChanged = errors.New("search rank changed")

// Search reads matches from the index, then the records themselves under the
// caller's current access. The index never supplies text.
func (x *Index) Search(ctx context.Context, scope core.Scope, query, kind string, limit int, cursor string) (Results, error) {
	out := Results{ProjectID: scope.ProjectID, Query: query, Kind: kind, Items: []Item{}}
	terms, ok := parseQuery(query)
	if !ok {
		return out, validation("Search for 1 to 12 words, up to 200 bytes.")
	}
	if kind != "" && !slices.Contains(Kinds, kind) || limit < 0 || limit > 100 || kind == "" && cursor != "" {
		return out, validation("Use kind job, note or finding, a limit from 1 to 100, and a cursor only with a kind.")
	}
	if limit == 0 {
		if limit = defaultLimit; kind == "" {
			limit = overviewSize
		}
	}
	filter := "search:v1:" + kind + ":" + query
	after, err := x.store.ParseCursor(scope, filter, cursor)
	if err != nil {
		return out, err
	}
	offset := int64(0)
	page := rankPage{}
	if after != "" {
		// Legacy offset-only cursors cannot be tied to a snapshot. Keep their
		// signature/scope checks, but require a restart rather than guessing.
		position := after
		page.expected = "legacy"
		if split := strings.LastIndexByte(after, ':'); split >= 0 {
			page.expected, position = after[:split], after[split+1:]
			if page.expected == "" {
				return out, validation("The cursor is invalid.")
			}
		}
		if offset, err = strconv.ParseInt(position, 10, 64); err != nil || offset < 0 || offset > maxOffset {
			return out, validation("The cursor is invalid.")
		}
	}
	matcher := currentMatcher{expression: match(terms)}
	defer matcher.close()
	hits, err := x.findRanked(ctx, scope.ProjectID, matcher.expression, kind, offset, int64(limit), int64(limit)+staleLookahead, &out.Counts, &out.Indexing, &page)
	if errors.Is(err, errRankChanged) {
		// As with an empty page, recheck current project authority before
		// returning any index-derived observation.
		if err := x.store.Read(ctx, scope, func(context.Context, *sql.Tx) error { return nil }); err != nil {
			return Results{ProjectID: scope.ProjectID, Items: []Item{}}, err
		}
		return out, core.Fail("search_cursor_changed", "Search results changed. Restart the search from the first page.", http.StatusConflict)
	}
	if err != nil {
		return out, err
	}
	// Always read, even without hits: this is where current access is checked.
	returned := map[string]int{}
	searched := map[string]int64{}
	if err = x.store.Read(ctx, scope, func(ctx context.Context, tx *sql.Tx) error {
		// Candidates are ordered by owner rank and then document rank. An
		// owner is emitted only once, after a current document matches.
		var last hit
		var emitted bool
		for _, h := range hits {
			if returned[h.kind] >= limit {
				continue
			}
			searched[h.kind] = h.place
			if h.kind != last.kind || h.owner != last.owner || h.part != last.part {
				last, emitted = h, false
			}
			if emitted {
				continue
			}
			item, found, err := h.read(ctx, tx, scope.ProjectID, terms, &matcher)
			if err != nil {
				return err
			}
			if found {
				out.Items = append(out.Items, item)
				returned[h.kind]++
				emitted = true
			}
		}
		return nil
	}); err != nil {
		return Results{ProjectID: scope.ProjectID, Items: []Item{}}, err
	}
	next := searched[kind]
	total := map[string]int64{"job": out.Counts.Job, "note": out.Counts.Note, "finding": out.Counts.Finding}[kind]
	if next > offset && total > next && next <= maxOffset {
		out.HasMore, out.Cursor = true, x.store.Cursor(scope, filter, page.current+":"+strconv.FormatInt(next, 10))
	}
	return out, nil
}

func (x *Index) find(ctx context.Context, project, expression, kind string, offset, limit int64, counts *Counts) ([]hit, error) {
	return x.findRanked(ctx, project, expression, kind, offset, limit, limit, counts, nil, nil)
}

func (x *Index) findRanked(ctx context.Context, project, expression, kind string, offset, requested, limit int64, counts *Counts, indexing *bool, page *rankPage) ([]hit, error) {
	ctx, cancel := context.WithTimeout(ctx, x.limit)
	defer cancel()
	// Two at a time, so searching cannot take the server over.
	select {
	case x.slots <- struct{}{}:
		defer func() { <-x.slots }()
	case <-ctx.Done():
		return nil, core.NormalizeStorageError(ctx.Err())
	}
	x.mu.RLock()
	defer x.mu.RUnlock()
	if x.reader == nil || x.readerDamaged.Load() {
		return nil, core.Fail("search_unavailable", "Search is starting up. Try again in a minute.", http.StatusServiceUnavailable)
	}
	// Capture readiness for the same generation before opening its read snapshot.
	if indexing != nil {
		*indexing = !x.built.Load() || x.startupPending.Load()
	}
	// Only the owner loop can dispose of this generation. Signal while its
	// read lock still prevents a concurrent close/replacement.
	readError := func(err error) error {
		if ctx.Err() == nil && damaged(err) {
			x.readerDamaged.Store(true)
		}
		return searchError(ctx, err)
	}
	// The registry and virtual table are read in one snapshot, so a concurrent
	// project deletion cannot leave a lookup pointing at a dropped table.
	tx, err := x.reader.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, readError(err)
	}
	defer tx.Rollback()
	if page != nil {
		revision, err := readState(ctx, tx, rankRevisionKey(project))
		if err != nil {
			return nil, readError(err)
		}
		page.current = x.rankGeneration + ":" + revision
		if page.expected != "" && page.expected != page.current {
			return nil, errRankChanged
		}
	}
	hasWords, err := projectHasWords(ctx, tx, project)
	if err != nil {
		return nil, readError(err)
	}
	if !hasWords {
		return nil, nil
	}
	querySQL := hitsSQL
	args := []any{expression, project, kind, offset, offset + limit, maxCandidates}
	if kind == "note" || kind == "finding" {
		querySQL = singletonHitsSQL
	} else {
		args = append(args, offset+requested)
	}
	rows, err := tx.QueryContext(ctx, strings.ReplaceAll(querySQL, "{{words}}", projectWords(project)), args...)
	if err != nil {
		return nil, readError(err)
	}
	defer rows.Close()
	byKind := map[string][]hit{}
	var candidates int
	for rows.Next() {
		var h hit
		var total int64
		if err = rows.Scan(&h.kind, &h.owner, &h.part, &h.place, &total, &h.source, &h.key, &h.revision); err != nil {
			return nil, readError(err)
		}
		// The SQL aggregate counts every selected document before returning
		// alternates. Refusal cannot require scanning thousands of rows in Go.
		if h.kind == "" {
			return nil, core.Fail("search_too_broad", "Too many matching documents in this search page. Narrow the query or reduce the page size.", http.StatusBadRequest)
		}
		switch h.kind {
		case "job":
			counts.Job = total
		case "note":
			counts.Note = total
		case "finding":
			counts.Finding = total
		}
		if (kind == "" || h.kind == kind) && h.place > offset && h.place <= offset+limit {
			candidates++
			if candidates > maxCandidates {
				return nil, core.Fail("search_too_broad", "Too many matching documents in this search page. Narrow the query or reduce the page size.", http.StatusBadRequest)
			}
			byKind[h.kind] = append(byKind[h.kind], h)
		}
	}
	if err = rows.Err(); err != nil {
		return nil, readError(err)
	}
	var hits []hit
	for _, name := range Kinds {
		hits = append(hits, byKind[name]...)
	}
	return hits, nil
}

func searchError(ctx context.Context, err error) error {
	if ctx.Err() != nil {
		err = errors.Join(ctx.Err(), err)
	}
	return core.NormalizeStorageError(err)
}

// Register mounts the search read.
func (x *Index) Register(mux apiroutes.Registrar) {
	apiroutes.Client(mux).HandleFunc("GET /api/v1/projects/{project_id}/search", func(w http.ResponseWriter, r *http.Request) {
		scope, err := apiroutes.Authorize(x.store, r)
		if err != nil {
			core.WriteError(w, err)
			return
		}
		query, err := core.QueryKeys(r, "validation_failed", "q", "kind", "limit", "cursor")
		if err != nil {
			core.WriteError(w, err)
			return
		}
		limit := 0
		if query.Has("limit") {
			if limit, err = strconv.Atoi(query.Get("limit")); err != nil || limit < 1 {
				core.WriteError(w, validation("Use a limit from 1 to 100."))
				return
			}
		}
		result, err := x.Search(r.Context(), scope, query.Get("q"), query.Get("kind"), limit, query.Get("cursor"))
		if err != nil {
			core.WriteError(w, err)
			return
		}
		core.WriteJSON(w, http.StatusOK, result)
	})
}
