package reviews

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/core"
)

func topologyOrdinaryTimeline(t *testing.T, f *apiFixture, patch bool) {
	t.Helper()
	numbers := []int64{7, 14, reviewTopologyMaxPull, 17}
	var queue []PullInput
	for _, number := range numbers {
		p := nativePull(number)
		p.State = "open"
		queue = append(queue, p)
	}
	f.observe(t, reviewRequest(0, queue), "topology-storage-initial")
	parent := sourcePull(numbers[0], "Observed parent")
	parent.Branches = &PullBranches{701, "feature", "develop"}
	competitor := sourcePull(numbers[1], "Observed competitor")
	competitor.State = "unknown"
	competitor.Branches = &PullBranches{701, "alternative", "develop"}
	fork := sourcePull(numbers[2], "Observed different repository")
	fork.Branches = &PullBranches{702, "feature", "feature"}
	publish := func(want int64, values ...PullInput) {
		t.Helper()
		numbers := make([]int64, 0, len(values))
		for _, v := range values {
			numbers = append(numbers, v.Number)
		}
		result, err := sourcePublish(f, sourcePins(t, f, numbers...), values...)
		if err != nil || result.Revision != want {
			t.Fatalf("publish revision %d: %+v %v", want, result, err)
		}
	}
	publish(2, parent, competitor, fork)
	parent.Title = "Metadata-only edit"
	publish(3, parent)
	competitor.Branches = &PullBranches{701, "feature", "develop"}
	publish(4, competitor)
	competitor.State = "closed"
	publish(5, competitor)

	// Isolate the journal retirement edge. The pull body and membership
	// remain untouched, exercising the independent retirement predicate.
	retirement := func(rev int64, put, commit bool) {
		t.Helper()
		tx := historyWriterTx(t, f)
		id := historyWriterSnapshot(t, tx, f.project, rev)
		write := newHistorySnapshotWrite(f.project, rev)
		if put {
			historyWriterStage(t, tx, write, parent.Number, 0, "superseded")
		} else if err := write.remove(t.Context(), tx, historyRetiredRecord, []any{parent.Number}); err != nil {
			t.Fatal(err)
		}
		if err := write.applyCurrent(t.Context(), tx, id, rev-1); err != nil {
			t.Fatal(err)
		}
		if patch {
			var found bool
			if err := tx.QueryRowContext(t.Context(), `SELECT EXISTS(SELECT 1 FROM review_topology_claims WHERE project_id=? AND kind='head' AND repository_id=701 AND ref='feature' AND end_revision IS NULL)`, f.project).Scan(&found); err != nil || found == put {
				t.Fatal("retirement-only write did not update its open head claim in the same transaction", found, err)
			}
		}
		if commit {
			if err := tx.Commit(); err != nil {
				t.Fatal(err)
			}
		} else if err := tx.Rollback(); err != nil {
			t.Fatal(err)
		}
	}
	if patch {
		retirement(6, true, false)
		var rev int64
		if err := f.store.DB().QueryRowContext(t.Context(), `SELECT revision FROM review_workspace WHERE project_id=?`, f.project).Scan(&rev); err != nil || rev != 5 {
			t.Fatalf("rollback moved workspace: %d %v", rev, err)
		}
		key := reviewTopologyKey{"head", 701, "feature"}
		if at := topologyClaimsAt(t, f, 5)[key]; at != (reviewTopologyCounts{1, 7}) {
			t.Fatal("rollback changed committed head evidence", at)
		}
	}
	retirement(6, true, true)
	retirement(7, false, true)
}

func topologyClaimsAt(t *testing.T, f *apiFixture, revision int64) map[reviewTopologyKey]reviewTopologyCounts {
	t.Helper()
	rows, err := f.store.DB().QueryContext(t.Context(), `SELECT kind,repository_id,ref,claims,sum_open_pull_numbers FROM review_topology_claims
 WHERE project_id=? AND start_revision<=? AND (end_revision IS NULL OR end_revision>?)`, f.project, revision, revision)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	got := map[reviewTopologyKey]reviewTopologyCounts{}
	for rows.Next() {
		var k reviewTopologyKey
		var c reviewTopologyCounts
		if err := rows.Scan(&k.kind, &k.repo, &k.ref, &c.claims, &c.sum); err != nil {
			t.Fatal(err)
		}
		if _, duplicate := got[k]; duplicate {
			t.Fatal("overlapping intervals", k)
		}
		got[k] = c
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return got
}

func topologyCompareLegacy(t *testing.T, f *apiFixture, first, last int64) {
	t.Helper()
	for revision := first; revision <= last; revision++ {
		var snapshot string
		if err := f.store.DB().QueryRowContext(t.Context(), `SELECT snapshot_id FROM review_snapshots WHERE project_id=? AND revision=?`, f.project, revision).Scan(&snapshot); err != nil {
			t.Fatal(err)
		}
		tx := historyWriterTx(t, f)
		nodes, _, err := readQueueNodes(t.Context(), tx, f.project, snapshot)
		if err != nil {
			t.Fatal(err)
		}
		if err := tx.Rollback(); err != nil {
			t.Fatal(err)
		}
		want := map[reviewTopologyKey]reviewTopologyCounts{}
		for _, n := range nodes {
			if n.metadata.Branches == nil {
				continue
			}
			branches := n.metadata.Branches
			all := reviewTopologyKey{"all_head", branches.HeadRepositoryID, branches.HeadRef}
			want[all] = want[all].plus(reviewTopologyCounts{1, n.number})
			if n.state != "open" && n.state != "unknown" {
				continue
			}
			d := reviewTopologyKey{"delivery", 0, branches.DeliveryRef}
			count := want[d]
			count.claims++
			want[d] = count
			h := reviewTopologyKey{"head", branches.HeadRepositoryID, branches.HeadRef}
			count = want[h]
			count.claims++
			if n.state == "open" {
				count.sum += n.number
			}
			want[h] = count
		}
		if got := topologyClaimsAt(t, f, revision); !reflect.DeepEqual(got, want) {
			t.Fatalf("revision %d topology does not match old snapshot search: got %+v want %+v", revision, got, want)
		}
	}
}

func TestReviewTopologyJournalTracksExactClaimsAndRetirement(t *testing.T) {
	f := newAPIFixture(t)
	topologyOrdinaryTimeline(t, f, true)
	topologyCompareLegacy(t, f, 1, 7)
	key := reviewTopologyKey{"head", 701, "feature"}
	for rev, want := range map[int64]reviewTopologyCounts{
		1: {}, 2: {1, 7}, 3: {1, 7}, 4: {2, 7}, 5: {1, 7}, 6: {}, 7: {1, 7},
	} {
		if got := topologyClaimsAt(t, f, rev)[key]; got != want {
			t.Fatalf("revision %d = %+v, want %+v", rev, got, want)
		}
	}
	var starts string
	if err := f.store.DB().QueryRowContext(t.Context(), `SELECT group_concat(start_revision,',') FROM (
 SELECT start_revision FROM review_topology_claims WHERE project_id=? AND kind='head' AND repository_id=701 AND ref='feature' ORDER BY start_revision
 )`, f.project).Scan(&starts); err != nil || starts != "2,4,5,7" {
		t.Fatal("unrelated revision split an immutable claim interval", starts, err)
	}
	if err := EnsureSchema(t.Context(), f.store); err != nil {
		t.Fatal("current exact layout does not reopen", err)
	}
}

func TestInstalledV7TopologyBackfillsQueueOnlyChanges(t *testing.T) {
	f := newAPIFixture(t)
	topologyOrdinaryTimeline(t, f, false)
	tx := historyWriterTx(t, f)
	// The source snapshots change only enrollment. Pull 7 remains open
	// with unchanged branch facts through removal and reenrollment.
	for i, queue := range [][]int64{
		{14, reviewTopologyMaxPull, 17},
		{7, 14, reviewTopologyMaxPull, 17},
	} {
		revision := int64(8 + i)
		snapshot := historyWriterSnapshot(t, tx, f.project, revision)
		version, err := RetainQueueMembership(t.Context(), tx, f.project, queue)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := tx.ExecContext(t.Context(), "INSERT INTO review_queue_snapshots VALUES (?,?,?)", f.project, snapshot, version); err != nil {
			t.Fatal(err)
		}
		if _, err := tx.ExecContext(t.Context(), "UPDATE review_workspace SET revision=?,snapshot_id=? WHERE project_id=?", revision, snapshot, f.project); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := tx.ExecContext(t.Context(), "DELETE FROM review_topology_claims WHERE project_id=?", f.project); err != nil {
		t.Fatal(err)
	}
	var tempPagesBefore, tempPagesAfter int64
	if err := tx.QueryRowContext(t.Context(), "PRAGMA temp.page_count").Scan(&tempPagesBefore); err != nil {
		t.Fatal(err)
	}
	if err := backfillReviewTopology(t.Context(), tx); err != nil {
		t.Fatal(err)
	}
	if err := tx.QueryRowContext(t.Context(), "PRAGMA temp.page_count").Scan(&tempPagesAfter); err != nil {
		t.Fatal(err)
	}
	if tempPagesAfter != tempPagesBefore {
		t.Fatalf("topology scratch grew SQLite TEMP from %d to %d pages", tempPagesBefore, tempPagesAfter)
	}
	if err := ValidateReviewTopologyHistory(t.Context(), tx); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	topologyCompareLegacy(t, f, 7, 9)
}

func TestReviewTopologyJournalSeekAcrossPages(t *testing.T) {
	f := newAPIFixture(t)
	count := reviewTopologyPage/2 + 3
	pulls := make([]PullInput, 0, count)
	numbers := make([]int64, 0, count)
	facts := make([]PullInput, 0, count)
	for i := int64(1); i <= int64(count); i++ {
		p := nativePull(i)
		p.State = "open"
		pulls = append(pulls, p)
		numbers = append(numbers, i)
		src := sourcePull(i, p.Title)
		src.Branches = &PullBranches{701, fmt.Sprintf("stack/pr-%03d", i), "develop"}
		facts = append(facts, src)
	}
	f.observe(t, reviewRequest(0, pulls), "topology-storage-page-fixture")
	// The journal must cross its page boundary, but these setup writes do
	// not require one large transaction. Retain every fact in both generations.
	const publishBatchSize = 20
	revision := int64(1)
	publish := func(label string) {
		t.Helper()
		for start := 0; start < len(facts); start += publishBatchSize {
			end := min(start+publishBatchSize, len(facts))
			revision++
			if receipt, err := sourcePublish(f, sourcePins(t, f, numbers[start:end]...), facts[start:end]...); err != nil || receipt.Revision != revision {
				t.Fatal(label, receipt, err)
			}
		}
	}
	publish("ordinary provider-fact publication failed")
	for i := range facts {
		facts[i].Branches = &PullBranches{701, fmt.Sprintf("restack/pr-%03d", facts[i].Number), "develop"}
	}
	publish("ordinary branch refresh failed")
	if err := EnsureSchema(t.Context(), f.store); err != nil {
		t.Fatal("current topology failed to reopen", err)
	}
	topologyCompareLegacy(t, f, 1, revision)
	claims := topologyClaimsAt(t, f, revision)
	if len(claims) != 2*count+1 || claims[reviewTopologyKey{"delivery", 0, "develop"}] != (reviewTopologyCounts{int64(count), 0}) {
		t.Fatal("grouped delivery claim or a late-page head was lost", len(claims))
	}

	rows, err := f.store.DB().QueryContext(t.Context(), "EXPLAIN QUERY PLAN "+reviewTopologyVisiblePull, f.project, int64(count), int64(2))
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var plan strings.Builder
	for rows.Next() {
		var id, parent, unused int
		var detail string
		if err := rows.Scan(&id, &parent, &unused, &detail); err != nil {
			t.Fatal(err)
		}
		fmt.Fprintln(&plan, detail)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	for _, membership := range []string{"review_pull_memberships", "review_retired_memberships"} {
		if !strings.Contains(plan.String(), "SEARCH "+membership+" USING INDEX ") ||
			strings.Contains(plan.String(), "SCAN "+membership) || strings.Contains(plan.String(), "USE TEMP B-TREE") {
			t.Fatalf("topology writer no longer seeks the bounded predecessor of %s:\n%s", membership, plan.String())
		}
	}
}

// Use ordinary native observations and provider refreshes to time the full
// exact-current startup check, not just its query dispatch. Both current and
// retired topology edges remain present when the store reopens.
func TestReviewTopologyCurrentStartupWithRetainedHistory(t *testing.T) {
	f := newAPIFixture(t)
	const pullCount = maxQueuePulls
	pulls := make([]PullInput, 0, pullCount)
	numbers := make([]int64, 0, pullCount)
	facts := make([]PullInput, 0, pullCount)
	for i := int64(1); i <= pullCount; i++ {
		p := nativePull(i)
		p.State = "open"
		pulls = append(pulls, p)
		numbers = append(numbers, i)
		src := sourcePull(i, p.Title)
		src.Branches = &PullBranches{701, "", "develop"}
		facts = append(facts, src)
	}
	f.observe(t, reviewRequest(0, pulls), "topology-current-witness-budget")
	// Keep each setup write small on race runners without reducing retained
	// history or changing the production writer and startup budgets.
	const generations, publishBatchSize = 14, 20
	revision := int64(1)
	for generation := 0; generation < generations; generation++ {
		for i := range facts {
			facts[i].Branches.HeadRef = fmt.Sprintf("stack/generation-%d/pr-%d", generation, facts[i].Number)
		}
		for lo := 0; lo < len(facts); lo += publishBatchSize {
			hi := min(lo+publishBatchSize, len(facts))
			revision++
			if got, err := sourcePublish(f, sourcePins(t, f, numbers[lo:hi]...), facts[lo:hi]...); err != nil || got.Revision != revision {
				t.Fatalf("publish ordinary revision %d: %+v %v", revision, got, err)
			}
		}
	}
	// The first generation adds delivery claims in batches; later
	// generations replace head refs without changing the delivery count.
	expectedDeliveryIntervals := (pullCount + publishBatchSize - 1) / publishBatchSize
	var claims int
	if err := f.store.DB().QueryRowContext(t.Context(), "SELECT count(*) FROM review_topology_claims").Scan(&claims); err != nil || claims != expectedDeliveryIntervals+2*generations*pullCount {
		t.Fatalf("expected a retained topology history, got %d: %v", claims, err)
	}
	before := topologyClaimsAt(t, f, revision)
	start := time.Now()
	if err := EnsureSchema(t.Context(), f.store); err != nil {
		t.Fatalf("current startup refused %d valid retained claims: %v", claims, err)
	}
	t.Logf("exact current startup over %d topology intervals: %s", claims, time.Since(start))
	if after := topologyClaimsAt(t, f, revision); !reflect.DeepEqual(before, after) {
		t.Fatal("read-only startup check altered topology claims")
	}
}

func TestReviewCurrentStartupRefusesExtraWitnessIndex(t *testing.T) {
	for _, table := range []string{"review_size_completions", "review_topology_claims"} {
		t.Run(table, func(t *testing.T) {
			f := newAPIFixture(t)
			if _, err := f.store.DB().ExecContext(t.Context(), "CREATE INDEX fixture_extra_witness ON "+table+"(project_id)"); err != nil {
				t.Fatal(err)
			}
			if err := EnsureSchema(t.Context(), f.store); err == nil || !strings.Contains(err.Error(), "does not match its schema version") {
				t.Fatalf("expected strict witness layout refusal; got %v", err)
			}
		})
	}
}
func TestReviewTopologyHistoryIndexedVersionMembership(t *testing.T) {
	f := newAPIFixture(t)
	pull := nativePull(1)
	f.observe(t, reviewRequest(0, []PullInput{pull}), "topology-index-first")
	fact := sourcePull(1, "Ordinary provider fact")
	fact.State = "unknown"
	fact.Branches = &PullBranches{701, "feature/one", "develop"}
	if _, err := sourcePublish(f, sourcePins(t, f, 1), fact); err != nil {
		t.Fatal(err)
	}
	fact.Title = "Ordinary later refresh"
	if _, err := sourcePublish(f, sourcePins(t, f, 1), fact); err != nil {
		t.Fatal(err)
	}
	publish := func(ordered ...int64) {
		t.Helper()
		tx := historyWriterTx(t, f)
		defer tx.Rollback()
		changed, err := PublishExecutionQueue(t.Context(), tx, core.Scope{ProjectID: f.project}, nil, ordered, 0)
		if err != nil || !changed {
			t.Fatal("ordinary execution selection did not publish", changed, err)
		}
		if err := tx.Commit(); err != nil {
			t.Fatal(err)
		}
	}
	publish(1, 2) // 4: add a peer, retain the same retained facts for PR 1.
	publish(2)    // 5: remove selection, without retiring PR 1 or replacing its facts.
	publish(1, 2) // 6: reselect.
	publish(2)    // 7: same version pair as 5, with another occurrence.
	publish(1, 2) // 8: reselect.
	publish(2, 1) // 9: pure reorder, no selection edge.
	publish(1, 2) // 10: reverse reorder, still no selection edge.

	key := reviewTopologyKey{"head", 701, "feature/one"}
	for _, rev := range []int64{4, 5, 6, 7, 8, 9, 10} {
		want := reviewTopologyCounts{1, 0}
		if rev == 5 || rev == 7 {
			want = reviewTopologyCounts{}
		}
		if got := topologyClaimsAt(t, f, rev)[key]; got != want {
			t.Fatalf("revision %d: got %+v want %+v", rev, got, want)
		}
	}
	var versionsBefore int
	if err := f.store.DB().QueryRowContext(t.Context(), `SELECT count(*) FROM review_pull_versions WHERE project_id=? AND number=1 AND version_revision>=3`, f.project).Scan(&versionsBefore); err != nil || versionsBefore != 1 {
		t.Fatal("selection transitions replaced otherwise unchanged pull facts", versionsBefore, err)
	}
	deltaRevs := func(want string) {
		t.Helper()
		var got string
		err := f.store.DB().QueryRowContext(t.Context(), reviewTopologySelectionBoundariesSQL+`
 SELECT group_concat(revision,',') FROM (
 SELECT revision FROM selection_boundaries WHERE project_id=? AND number=1 ORDER BY revision
 )`, f.project).Scan(&got)
		if err != nil || got != want {
			t.Fatalf("wrong independent selection-only boundaries: %q want %q (%v)", got, want, err)
		}
	}
	deltaRevs("5,6,7,8")
	var occurrences, pairs int
	if err := f.store.DB().QueryRowContext(t.Context(), reviewTopologySelectionBoundariesSQL+`
 SELECT (SELECT count(*) FROM transitions WHERE project_id=?1), (SELECT count(*) FROM pairs WHERE project_id=?1)`, f.project).Scan(&occurrences, &pairs); err != nil || occurrences != 7 || pairs != 5 {
		t.Fatal("ordinary repeated versions should share pair work without losing occurrence revisions", occurrences, pairs, err)
	}

	other := *f
	other.project = "project-review-second"
	if _, err := f.store.DB().ExecContext(t.Context(), `INSERT INTO projects(id,name,github_repository_id,repository) VALUES('project-review-second','Other test project',702,'owner/other');
 INSERT INTO project_handles VALUES('project-review-second','project-review-second')`); err != nil {
		t.Fatal(err)
	}
	request := reviewRequest(0, []PullInput{pull})
	request.RepositoryID = 702
	other.observe(t, request, "topology-index-other-project")

	var snapshots, versions int
	if err := f.store.DB().QueryRowContext(t.Context(), `SELECT count(*),count(DISTINCT queue_version) FROM review_queue_snapshots WHERE project_id=?`, f.project).Scan(&snapshots, &versions); err != nil || snapshots != 10 || versions != 4 {
		t.Fatal("ordinary fixture must reuse and change immutable queue versions", snapshots, versions, err)
	}
	if err := EnsureSchema(t.Context(), f.store); err != nil {
		t.Fatal("current topology failed to reopen across projects", err)
	}
	topologyCompareLegacy(t, f, 1, 10)
	topologyCompareLegacy(t, &other, 1, 1)
	// The retained floor is a trusted witness at an existing snapshot.
	// Its selection seeds the first slice, not a synthetic transition.
	if _, err := f.store.DB().ExecContext(t.Context(), "INSERT INTO metadata(key,value) VALUES(?, '6')", core.ReviewHistoryFloorPrefix+f.project); err != nil {
		t.Fatal(err)
	}
	deltaRevs("7,8")
	if err := EnsureSchema(t.Context(), f.store); err != nil {
		t.Fatal("current topology failed to reopen at its committed floor", err)
	}

	rows, err := f.store.DB().QueryContext(t.Context(), "EXPLAIN QUERY PLAN "+reviewTopologyHistoryEdgesSQL, f.project)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var plan strings.Builder
	for rows.Next() {
		var id, parent, unused int
		var detail string
		if err := rows.Scan(&id, &parent, &unused, &detail); err != nil {
			t.Fatal(err)
		}
		fmt.Fprintln(&plan, detail)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"MATERIALIZE referenced_versions", "MATERIALIZE version_members",
		"SEARCH s USING INDEX sqlite_autoindex_review_snapshots_2 (project_id=? AND revision>?)",
		"SEARCH v USING INDEX sqlite_autoindex_review_queue_versions_1 (project_id=? AND id=?)",
		"SEARCH snapshot USING INDEX sqlite_autoindex_review_snapshots_2 (project_id=? AND revision=?)",
		"SEARCH m USING AUTOMATIC COVERING INDEX (number=? AND project_id=? AND queue_version=? AND lookup_number=?)",
		"SEARCH other USING AUTOMATIC COVERING INDEX (number=? AND project_id=? AND queue_version=? AND lookup_number=?)",
		"SEARCH d USING AUTOMATIC COVERING INDEX (project_id=? AND prior_version=? AND queue_version=?)",
	} {
		if !strings.Contains(plan.String(), want) {
			t.Fatalf("missing %q in historical membership plan:\n%s", want, plan.String())
		}
	}
	if strings.Count(plan.String(), "SCAN member VIRTUAL TABLE") != 1 {
		t.Fatalf("queue expansion is not a single shared loop:\n%s", plan.String())
	}
	t.Log(plan.String())
}

func TestInstalledV7ExecutionRetirementRequiresExactRequestAndConfiguration(t *testing.T) {
	const source = "execution-queue-removal"
	const before = `[7,14,21]`
	const after = `[7,21]`
	const body = `{"expected_revision":3,"repository_id":701,"source":"execution-queue-removal","queue":[],"retired":[{"number":14,"reason":"superseded"}]}`
	digestOf := func(v string) string {
		sum := sha256.Sum256([]byte(v))
		return hex.EncodeToString(sum[:])
	}
	for _, tc := range []struct {
		name, source, body, after string
		want                      bool
	}{
		{"matching execution removal", source, body, after, true},
		{"caller-selected source alone", source, "{}", after, false},
		{"reordered configuration", source, body, `[21,7]`, false},
		{"no configuration change", source, body, before, false},
		{"other source", "other", body, after, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := provenInstalledV7ExecutionRetirement(14, 4, 701, "superseded", tc.source, digestOf(tc.body), digestOf(before), before, digestOf(tc.after), tc.after); got != tc.want {
				t.Fatalf("proven execution ownership = %v, want %v", got, tc.want)
			}
		})
	}
}
