package reviewexec

import (
	"context"
	"database/sql"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/fixturestore"
	"github.com/FireController-FireDevOps/FireController/internal/githubhook"
	"github.com/FireController-FireDevOps/FireController/internal/reviews"
)

// The live database on 21 Dec 2026, rounded up: about 360k events, 24k review
// selections, 9k attempts with 28k transitions and 50k closed pull request
// memberships. Two queries that were quick
// on the small fixtures of every other test took most of the server at this
// size, so the reads that run every second or on every page are held to a
// budget here.
const (
	realSizeEvents     = 400_000
	realSizeSelections = 25_000
	realSizeAttempts   = 10_000
	realSizeSnapshots  = 50_000
	realSizeFindings   = 20_000
	realSizeMerged     = 1_000
)

// fillRealSizeHistory adds finished history around a live fixture. None of it
// is current work, so no read below may cost more because it exists.
func fillRealSizeHistory(t *testing.T, f *attemptFixture, r Run) {
	t.Helper()
	// Replaced finding versions are kept without the runs around them.
	f.store.DB().SetMaxOpenConns(1)
	if _, err := f.store.DB().Exec(`PRAGMA foreign_keys=OFF`); err != nil {
		t.Fatal(err)
	}
	tx, err := f.store.DB().Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	const series = `WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i+1 FROM n WHERE i<%d) `
	const at = `strftime('%Y-%m-%dT%H:%M:%fZ','now','-1 day','-'||i||' minutes')`
	hash := func(prefix string) string { return fmt.Sprintf(`printf('%s%%0%dx',i)`, prefix, 64-len(prefix)) }
	for _, step := range []struct {
		rows int
		sql  string
		args []any
	}{
		{realSizeEvents, `INSERT INTO events(project_id,event_type,resource_id,revision,actor_id,payload_json,created_at)
SELECT ?1,CASE i%6 WHEN 0 THEN 'review.observed' WHEN 1 THEN 'review.selection_updated' WHEN 2 THEN 'review.capture_observed' WHEN 3 THEN 'message.sent' WHEN 4 THEN 'review.operation_updated' ELSE 'job.updated' END,
 'past_resource_'||(i/4),1+i%4,'past-actor',json_object('detail',printf('%.*c',160,'x')),` + at + ` FROM n`, []any{r.ProjectID}},
		{realSizeSelections, `INSERT INTO review_selections SELECT 'past_selection_'||i,project_id,actor_id,worker_id,CASE i%2 WHEN 0 THEN 'cli' ELSE 'hosted' END,configuration_revision,policy_revision,capability_fingerprint,1000+i%200,'held','head_moved',3,NULL,` + at + `,` + at + ` FROM review_selections,n WHERE id=?1`, []any{r.ID}},
		{realSizeSelections, `INSERT INTO review_automatic_selections SELECT 'past_selection_'||i,project_id,scheduling_revision,` + hash("a") + `,` + hash("b") + `,1000+i%200,` + hash("c") + `,actor_id,worker_id,credential_id FROM review_automatic_selections,n WHERE selection_id=?1`, []any{r.ID}},
		{realSizeAttempts, `INSERT INTO review_operations(id,project_id,actor_id,worker_id,configuration_revision,pull_number,channel,head_sha,state,revision,reason,attempt_id,created_at,updated_at,capability_fingerprint,policy_revision)
SELECT 'past_operation_'||i,project_id,actor_id,worker_id,configuration_revision,1000+i%200,CASE i%2 WHEN 0 THEN 'cli' ELSE 'hosted' END,printf('%040x',i),'failed',4,'source_changed','past_attempt_'||i,` + at + `,` + at + `,capability_fingerprint,policy_revision FROM review_selections,n WHERE id=?1`, []any{r.ID}},
		{realSizeAttempts, `INSERT INTO review_execution_attempts SELECT 'past_attempt_'||i,'past_operation_'||i,?1,'coderabbit','test-account','failed',3,'{}','{}','','[]' FROM n`, []any{r.ProjectID}},
		{realSizeAttempts, `INSERT INTO review_execution_transitions(attempt_id,revision,state,reason,external_id,created_at)
SELECT 'past_attempt_'||i,s.value+1,CASE s.value WHEN 0 THEN 'preparing' WHEN 1 THEN 'active' ELSE 'failed' END,CASE s.value WHEN 0 THEN '' WHEN 1 THEN 'admitted' ELSE 'source_changed' END,'',` + at + ` FROM n,json_each('[0,1,2]') s`, nil},
		{realSizeAttempts, `INSERT INTO review_operation_waits SELECT 'past_operation_'||i,'past_attempt_'||i,` + at + `,0 FROM n`, nil},
		{realSizeAttempts, `INSERT INTO review_hosted_preflight SELECT 'past_attempt_'||i,?1,json_object('input',json_object('observation',json_object('Reason','provider_quota_available','RetryNotBefore',` + at + `)),'detail',printf('%.*c',1500,'x')) FROM n WHERE i%2=1`, []any{r.ProjectID}},
		{realSizeSnapshots, `INSERT INTO review_snapshots SELECT ?1,'past_snapshot_'||i,1000000+i,801,'fixture',` + at + `,` + at + `,` + hash("d") + ` FROM n`, []any{r.ProjectID}},
		{realSizeSnapshots - 1, `INSERT INTO review_pull_versions(project_id,number,version_revision,title,state,head_sha,base_ref,base_sha,ci_state,mergeability,complete,run_count,attempt_count,recent_runs_json,latest_attempts_json)
SELECT ?1,1000+i%200,1000000+i,'Past PR','merged',printf('%040x',i),'main',printf('%040x',i),'success','mergeable',1,0,0,'[]','[]' FROM n`, []any{r.ProjectID}},
		{realSizeSnapshots - 1, `INSERT INTO review_pull_memberships SELECT ?1,1000+i%200,1000000+i,1000001+i,1000000+i,i FROM n`, []any{r.ProjectID}},
		// One run's findings, observed again and again: only its last version counts.
		{realSizeFindings, `INSERT INTO review_finding_versions(project_id,run_id,run_version_revision,pull_number,position,source_finding_id,text_revision,disposition,decision_reason,actor,decided_at,fix_sha,proof_note,resolved_at)
SELECT ?1,'past_run',1+i/10,1000,i%10,'finding_'||(i%10),1,'deferred',printf('%.*c',400,'x'),'past-actor','2026-12-01T00:00:00Z','','','' FROM n`, []any{r.ProjectID}},
		{1, `INSERT INTO review_run_versions VALUES(?1,'past_run',1,1000,'native','past-source','cli',printf('%040x',1),'','','completed',1,1,'','',9,0,0,1,0,'[]')`, []any{r.ProjectID}},
		{10, `INSERT INTO review_finding_texts(project_id,run_id,source_finding_id,text_revision,title,detail,severity) SELECT ?1,'past_run','finding_'||(i%10),1,'Past finding','','low' FROM n`, []any{r.ProjectID}},
		{1, `INSERT INTO review_run_memberships VALUES(?1,'past_run',1,NULL,1,1000,0)`, []any{r.ProjectID}},
		{1, `INSERT INTO review_current_runs VALUES(?1,'past_run',1,1000,0)`, []any{r.ProjectID}},
		// Merged pull requests stay current members; the one route names the open one.
		{1, `INSERT INTO review_route_entries VALUES('review_route_past',?1,0,2,1,1,'2026-12-01T00:00:00Z','{}')`, []any{r.ProjectID}},
		{realSizeMerged, `INSERT INTO review_pull_memberships SELECT ?1,2000+i,1000000+i,NULL,1000000+i,10+i FROM n`, []any{r.ProjectID}},
		{realSizeMerged, `INSERT INTO review_current_pulls SELECT ?1,2000+i,1000000+i,10+i FROM n`, []any{r.ProjectID}},
		{realSizeMerged, `INSERT INTO review_pull_versions(project_id,number,version_revision,title,state,head_sha,base_ref,base_sha,ci_state,mergeability,complete,run_count,attempt_count,recent_runs_json,latest_attempts_json)
SELECT ?1,2000+i,1000000+i,'Merged PR','merged',printf('%040x',i),'main',printf('%040x',i),'success','mergeable',1,0,0,'[]','[]' FROM n`, []any{r.ProjectID}},
		// Each merged pull request keeps its last run, and past reviews their results.
		{realSizeMerged, `INSERT INTO review_run_versions SELECT ?1,'merged_run_'||i,1000000+i,2000+i,'native','merged-source-'||i,'cli',printf('%040x',i),'','','completed',1,1,'2026-12-01T00:00:00Z','2026-12-01T00:10:00Z',0,0,0,1,0,'[]' FROM n`, []any{r.ProjectID}},
		{realSizeMerged, `INSERT INTO review_run_memberships SELECT ?1,'merged_run_'||i,1000000+i,NULL,1000000+i,2000+i,0 FROM n`, []any{r.ProjectID}},
		{realSizeMerged, `INSERT INTO review_current_runs SELECT ?1,'merged_run_'||i,1000000+i,2000+i,0 FROM n`, []any{r.ProjectID}},
		{realSizeAttempts, `INSERT INTO review_execution_evidence SELECT 'past_evidence_'||i,?1,'past_attempt_'||i,'past_operation_'||i,json_object('detail',printf('%.*c',1500,'x')),` + hash("e") + ` FROM n`, []any{r.ProjectID}},
		{realSizeAttempts, `INSERT INTO review_activity_evidence SELECT 'past_attempt_'||i,?1,json_object('kind','cli_process_spawned') FROM n`, []any{r.ProjectID}},
		{realSizeAttempts, `INSERT INTO review_checkpoint_publications SELECT 'past_checkpoint_'||i,?1,'past_evidence_'||i,'published',1,` + at + `,json_object('detail',printf('%.*c',1500,'x')) FROM n`, []any{r.ProjectID}},
		// The queued pull request itself: one open membership among them.
		{1, `INSERT INTO review_pull_versions(project_id,number,version_revision,title,state,head_sha,base_ref,base_sha,ci_state,mergeability,complete,run_count,attempt_count,recent_runs_json,latest_attempts_json)
SELECT ?1,2,1050000,'Queued PR','open',printf('%.*c',40,'a'),'main',printf('%.*c',40,'b'),'success','mergeable',1,0,0,'[]','[]'`, []any{r.ProjectID}},
		{1, `INSERT INTO review_pull_memberships VALUES(?1,2,1050000,NULL,1050000,0)`, []any{r.ProjectID}},
		{1, `INSERT INTO review_current_pulls VALUES(?1,2,1050000,0)`, []any{r.ProjectID}},
		{1, `INSERT INTO review_workspace VALUES(?1,1050000,'past_snapshot_50000')`, []any{r.ProjectID}},
		{1, `INSERT INTO review_current_totals(project_id,pull_number,run_count,attempt_count,incomplete_run_count) VALUES(?1,2,0,0,0)`, []any{r.ProjectID}},
		{1, `INSERT INTO review_queue_versions VALUES(?1,printf('%064d',1),'[2]')`, []any{r.ProjectID}},
		{1, `INSERT INTO review_queue_snapshots VALUES(?1,'past_snapshot_50000',printf('%064d',1))`, []any{r.ProjectID}},
	} {
		if _, err := tx.Exec(fmt.Sprintf(series, step.rows)+step.sql, step.args...); err != nil {
			t.Fatal(step.sql[:60], err)
		}
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if _, err := f.store.DB().Exec(`PRAGMA foreign_keys=ON`); err != nil {
		t.Fatal(err)
	}
}

func TestRepeatedReviewReadsStaySmallAtRealSize(t *testing.T) {
	f, r := sourceRetryFixture(t)
	revision, on := int64(1), true
	if _, err := f.e.ConfigureScheduling(t.Context(), selectionScope(t, f, attemptProject, f.writer, "write"), "enable-both", SchedulingRequest{ExpectedRevision: &revision, AutomaticHosted: &on, AutomaticCLI: &on}); err != nil {
		t.Fatal(err)
	}
	fillRealSizeHistory(t, f, r)
	f.store.DB().SetMaxOpenConns(1)
	scope := evidenceReadScope(t, f, attemptProject, f.reader)
	readers := map[string]TargetReader{"test-capability": &refreshTestReader{}}
	options, err := lifecycleOptions(nil)
	if err != nil {
		t.Fatal(err)
	}
	schedule := newLifecycleSchedule(options)
	attachLifecycleHints(t, f, schedule)
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	plan := func(generate func(context.Context, map[string]TargetReader) (bool, error)) func() {
		return func() { _, err := generate(t.Context(), readers); must(err) }
	}
	claim := func() {
		_, err := f.e.claimLifecycleLane(t.Context(), readers, schedule, lifecycleMetadata)
		must(err)
	}
	mux := http.NewServeMux()
	reviews.Register(mux, f.store)
	page := func(path string) {
		t.Helper()
		r := httptest.NewRequest(http.MethodGet, "/api/v1/projects/"+attemptProject+"/reviews/"+path, nil)
		r.Header.Set("Authorization", "Bearer "+f.reader)
		r.Header.Set("X-FC-Review-Start", "v2")
		r.Header.Set("X-FC-Queue-Topology", "v1")
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, r)
		if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"items":[{`) {
			t.Fatal(path, w.Code, w.Body)
		}
	}
	claim() // Leaves the only queued pull claimed: later polls are idle.
	for _, read := range []struct {
		name   string
		budget int32
		run    func()
	}{
		{"planning Hosted reviews", 3000, plan(f.e.generateAutomaticHosted)},
		{"planning CLI reviews", 3000, plan(f.e.generateAutomaticCLI)},
		{"first poll after a change", 1000, func() { schedule.stored[lifecycleMetadata] = nil; claim() }},
		{"idle poll", 0, claim},
		{"webhook hint", 200, func() {
			must(f.e.HintGitHub(t.Context(), githubhook.Hint{RepositoryID: 801, HeadSHA: strings.Repeat("a", 40), CI: true}))
		}},
		{"fronts page", 3000, func() { _, err := f.e.ReadNextReviews(t.Context(), scope); must(err) }},
		{"round progress page", 3000, func() {
			_, err := f.e.readRoundProgress(t.Context(), scope, []int64{2}, roundProgressView{})
			must(err)
		}},
		{"round progress with lane status", 3000, func() {
			_, err := f.e.readRoundProgress(t.Context(), scope, []int64{2}, roundProgressView{stages: true, queueDetails: true, activity: true, sourceRetry: true, replyWait: true, queuedSince: true, fixes: true, incomingRoutes: true, confirmedStart: true, queuePlace: true})
			must(err)
		}},
		{"queue page", 1000, func() { page("queue?limit=20&view=recent&include_merge_status=true") }},
		{"one pull request's round history", 500, func() { page("pulls/2001/runs?limit=20&view=timeline") }},
		{"routed findings", 500, func() { _, err := f.e.ReadRoutedFindings(t.Context(), scope, 0, 20, ""); must(err) }},
		{"deferred findings", 500, func() {
			page, err := reviews.ReadDeferredFindings(t.Context(), f.store, scope, 0, 1, "")
			must(err)
			if page.Total != 9 {
				t.Fatalf("deferred findings counted %d, not the current run version's 9", page.Total)
			}
		}},
		{"account chat cooldown", 100, func() {
			must(f.e.readAdmission(t.Context(), func(ctx context.Context, tx *sql.Tx) error {
				_, err := hostedChatCooldownUntil(ctx, tx, "coderabbit", "test-account", time.Now())
				return err
			}))
		}},
		{"admissions since the last allowance", 100, func() {
			must(f.e.readAdmission(t.Context(), func(ctx context.Context, tx *sql.Tx) error {
				_, err := cliAdmittedSince(ctx, tx, "coderabbit", "test-account", "", time.Now())
				return err
			}))
		}},
	} {
		started := time.Now()
		pages := fixturestore.PagesRead(t, f.store.DB(), read.run)
		t.Logf("%-36s %7d pages %s", read.name, pages, time.Since(started).Round(time.Microsecond))
		if pages > read.budget {
			t.Errorf("%s read %d database pages; its budget is %d. It probably reads a whole history table: add an index or start from the current rows.", read.name, pages, read.budget)
		}
	}
}
