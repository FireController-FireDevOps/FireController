package reviewexec

import (
	"context"
	"database/sql"
	"encoding/binary"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"modernc.org/libc"
	sqlite3 "modernc.org/sqlite/lib"

	"github.com/FireController-FireDevOps/FireController/internal/githubhook"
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
)

// fillRealSizeHistory adds finished history around a live fixture. None of it
// is current work, so no read below may cost more because it exists.
func fillRealSizeHistory(t *testing.T, f *attemptFixture, r Run) {
	t.Helper()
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
		{realSizeAttempts, `INSERT INTO review_execution_attempts SELECT 'past_attempt_'||i,'past_operation_'||i,?1,'coderabbit','test-account','failed',3,'{}','{}','' FROM n`, []any{r.ProjectID}},
		{realSizeAttempts, `INSERT INTO review_execution_transitions(attempt_id,revision,state,reason,external_id,created_at)
SELECT 'past_attempt_'||i,s.value+1,CASE s.value WHEN 0 THEN 'preparing' WHEN 1 THEN 'active' ELSE 'failed' END,CASE s.value WHEN 0 THEN '' WHEN 1 THEN 'admitted' ELSE 'source_changed' END,'',` + at + ` FROM n,json_each('[0,1,2]') s`, nil},
		{realSizeAttempts, `INSERT INTO review_operation_waits SELECT 'past_operation_'||i,'past_attempt_'||i,` + at + `,0 FROM n`, nil},
		{realSizeAttempts, `INSERT INTO review_hosted_preflight SELECT 'past_attempt_'||i,?1,json_object('input',json_object('observation',json_object('Reason','provider_quota_available','RetryNotBefore',` + at + `)),'detail',printf('%.*c',1500,'x')) FROM n WHERE i%2=1`, []any{r.ProjectID}},
		{realSizeSnapshots, `INSERT INTO review_snapshots SELECT ?1,'past_snapshot_'||i,1000000+i,801,'fixture',` + at + `,` + at + `,` + hash("d") + ` FROM n`, []any{r.ProjectID}},
		{realSizeSnapshots - 1, `INSERT INTO review_pull_versions(project_id,number,version_revision,title,state,head_sha,base_ref,base_sha,ci_state,mergeability,complete,run_count,attempt_count,recent_runs_json,latest_attempts_json)
SELECT ?1,1000+i%200,1000000+i,'Past PR','merged',printf('%040x',i),'main',printf('%040x',i),'success','mergeable',1,0,0,'[]','[]' FROM n`, []any{r.ProjectID}},
		{realSizeSnapshots - 1, `INSERT INTO review_pull_memberships SELECT ?1,1000+i%200,1000000+i,1000001+i,1000000+i,i FROM n`, []any{r.ProjectID}},
		// The queued pull request itself: one open membership among them.
		{1, `INSERT INTO review_pull_versions(project_id,number,version_revision,title,state,head_sha,base_ref,base_sha,ci_state,mergeability,complete,run_count,attempt_count,recent_runs_json,latest_attempts_json)
SELECT ?1,2,1050000,'Queued PR','open',printf('%.*c',40,'a'),'main',printf('%.*c',40,'b'),'success','mergeable',1,0,0,'[]','[]'`, []any{r.ProjectID}},
		{1, `INSERT INTO review_pull_memberships VALUES(?1,2,1050000,NULL,1050000,0)`, []any{r.ProjectID}},
		{1, `INSERT INTO review_current_pulls VALUES(?1,2,1050000,0)`, []any{r.ProjectID}},
		{1, `INSERT INTO review_workspace VALUES(?1,1050000,'past_snapshot_50000')`, []any{r.ProjectID}},
	} {
		if _, err := tx.Exec(fmt.Sprintf(series, step.rows)+step.sql, step.args...); err != nil {
			t.Fatal(step.sql[:60], err)
		}
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
}

// pagesRead counts the database pages a read visits on the store's one
// connection. Unlike elapsed time, it is the same on every machine.
func pagesRead(t *testing.T, db *sql.DB, read func()) int32 {
	t.Helper()
	count := func() (total int32) {
		conn, err := db.Conn(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close()
		if err = conn.Raw(func(raw any) error {
			c := reflect.ValueOf(raw).Elem()
			tls := (*libc.TLS)(c.FieldByName("tls").UnsafePointer())
			values := tls.Alloc(8)
			defer tls.Free(8)
			for _, status := range []int32{sqlite3.SQLITE_DBSTATUS_CACHE_HIT, sqlite3.SQLITE_DBSTATUS_CACHE_MISS} {
				if code := sqlite3.Xsqlite3_db_status(tls, uintptr(c.FieldByName("db").Uint()), status, values, values+4, 0); code != sqlite3.SQLITE_OK {
					return fmt.Errorf("sqlite status %d", code)
				}
				total += int32(binary.NativeEndian.Uint32(libc.GoBytes(values, 4)))
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		return total
	}
	before := count()
	read()
	return count() - before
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
		{"fronts page", 3000, func() { _, err := f.e.ReadFronts(t.Context(), scope); must(err) }},
		{"round progress page", 3000, func() {
			_, err := f.e.readRoundProgress(t.Context(), scope, []int64{2}, roundProgressView{})
			must(err)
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
		pages := pagesRead(t, f.store.DB(), read.run)
		t.Logf("%-36s %7d pages %s", read.name, pages, time.Since(started).Round(time.Microsecond))
		if pages > read.budget {
			t.Errorf("%s read %d database pages; its budget is %d. It probably reads a whole history table: add an index or start from the current rows.", read.name, pages, read.budget)
		}
	}
}
