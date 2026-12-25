package core

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/cimodel"
	"github.com/FireController-FireDevOps/FireController/internal/reviewprovider"
)

func TestNamedCIWatchBindingV8PreservesExplicitProjectAndWorker(t *testing.T) {
	ctx := t.Context()
	s, _ := multiConnectorFixture(t, 2)
	multiConnectorBind(t, s, 1)
	tx, err := s.writer.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if err := BindConnectorCredential(ctx, tx, "connector", multiConnectorProject(0), AllWorkers); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if err := s.EnsureOAuthSchema(ctx); err != nil {
		t.Fatal(err)
	}
	if err := EnsureNamedCIWatchSchema(ctx, s); err != nil {
		t.Fatal(err)
	}

	// The test exercises real Store/HTTP authorization. The two other
	// domains' read-only fixture projections are seeded without starting services.
	multiConnectorExec(t, s, `CREATE TABLE worker_pause_state(project_id TEXT,worker_id TEXT,revision INTEGER,paused INTEGER,PRIMARY KEY(project_id,worker_id))`)
	multiConnectorExec(t, s, `CREATE TABLE review_execution_config(project_id TEXT PRIMARY KEY,revision INTEGER,body_json TEXT)`)
	for n := range 2 {
		multiConnectorExec(t, s, `INSERT INTO review_execution_config VALUES(?,1,'{"capability_id":"reader"}')`, multiConnectorProject(n))
	}
	// Give the same tracked credential two valid worker choices in the first
	// project. An explicitly selected other worker remains independent.
	p := multiConnectorProject(0)
	other := multiConnectorProject(1)
	scope, err := s.authorizedProjectScope(multiConnectorRequest(s, p, "worker"), "write")
	if err != nil {
		t.Fatal(err)
	}
	otherWorker, err := s.authorizedProjectScope(multiConnectorRequest(s, p, "other-worker"), "write")
	if err != nil {
		t.Fatal(err)
	}
	otherProject, err := s.authorizedProjectScope(multiConnectorRequest(s, other, "worker"), "write")
	if err != nil {
		t.Fatal(err)
	}

	pin := NamedCIWatchReaderPin{Capability: "reader", Fingerprint: strings.Repeat("e", 64), Revision: 1, Account: 112}
	preflight, err := s.PreflightNamedCIWatchEnrollment(ctx, scope, pin)
	if err != nil || preflight.credential != "connector" || preflight.project != p || preflight.worker != "worker" || preflight.RepositoryID != 1 {
		t.Fatalf("preflight lost explicit binding: %#v %v", preflight, err)
	}
	selected, err := s.PreflightNamedCIWatchEnrollment(ctx, otherWorker, pin)
	if err != nil || selected.worker != "other-worker" {
		t.Fatalf("explicit second worker was not honored: %#v %v", selected, err)
	}
	cmp := cimodel.NamedWatchIdentity{Repository: preflight.Repository, RepositoryID: 1, HeadSHA: strings.Repeat("a", 40), BaseSHA: strings.Repeat("b", 40), MergeSHA: strings.Repeat("c", 40),
		BaseRef: "stack", GateRef: "main", JobName: "Named job", CheckName: "Named check", PullNumber: 23, WorkflowID: 35, RunID: 47, Attempt: 2, JobID: 59, CheckRunID: 60, CheckSuiteID: 61, CheckAppID: 62, AccountID: 112}
	// Test the complete private registration transaction separately from the
	// status fixture using a different exact workflow with no live provider.
	candidate := cmp
	candidate.WorkflowID++
	intent := NamedCIWatchIntent{PullNumber: candidate.PullNumber, WorkflowID: candidate.WorkflowID, HeadSHA: candidate.HeadSHA, BaseSHA: candidate.BaseSHA, JobName: candidate.JobName, TTL: 15 * time.Minute}
	var zeroEnrollment reviewprovider.NamedWaitRegistration
	if pending, err := s.EnrollNamedCIWatch(ctx, scope, "fixture-enrollment", preflight, candidate, zeroEnrollment, intent); err == nil || pending.ID != "" {
		t.Fatal("unsealed input enrolled a watch")
	}
	qualified := func(got cimodel.NamedWatchIdentity) bool { return got == candidate }
	first, err := s.enrollNamedCIWatch(ctx, scope, "fixture-enrollment", preflight, candidate, qualified, intent)
	if err != nil || first.ID == "" || first.SettledAt != nil {
		t.Fatalf("sealed fixture registration unavailable: %#v %v", first, err)
	}
	committed, err := s.ReadNamedCIWatchStatus(ctx, scope, first.ID, pin)
	if err != nil || committed.ID != first.ID || committed.ExpiresAt != first.ExpiresAt || committed.SettledAt != nil {
		t.Fatalf("registration result differs from committed status: %#v, %#v, %v", first, committed, err)
	}
	retryEnrollment, found, err := s.ReplayNamedCIWatchEnrollment(ctx, scope, "fixture-enrollment", preflight, intent)
	if err != nil || !found || retryEnrollment.ID != first.ID || retryEnrollment.ExpiresAt != first.ExpiresAt {
		t.Fatalf("same enrollment was not replayed: %#v %t %v", retryEnrollment, found, err)
	}
	changed := intent
	changed.TTL += time.Second
	if _, _, err := s.ReplayNamedCIWatchEnrollment(ctx, scope, "fixture-enrollment", preflight, changed); err == nil {
		t.Fatal("altered intent replayed the original receipt")
	}
	// The new key must neither return a watch that expires too soon nor
	// change the original receipt's expiry.
	longer := intent
	longer.TTL = time.Hour
	tooShort, err := s.enrollNamedCIWatch(ctx, scope, "fixture-longer-enrollment", preflight, candidate, qualified, longer)
	var conflict *Error
	if !errors.As(err, &conflict) || conflict.Code != "conflict" || tooShort.ID != "" {
		t.Fatalf("longer enrollment did not explicitly conflict: %#v %v", tooShort, err)
	}
	shorter := intent
	shorter.TTL = 5 * time.Minute
	reused, err := s.enrollNamedCIWatch(ctx, scope, "fixture-shorter-enrollment", preflight, candidate, qualified, shorter)
	if err != nil || reused.ID != first.ID || reused.ExpiresAt != first.ExpiresAt {
		t.Fatalf("equivalent watch covering the requested lifetime was not reused: %#v %v", reused, err)
	}
	if _, _, err := s.ReplayNamedCIWatchEnrollment(ctx, otherWorker, "fixture-enrollment", preflight, intent); err == nil {
		t.Fatal("another worker replayed the original receipt")
	}
	body, err := json.Marshal(registeredNamedCIWatchIdentity{NamedWatchIdentity: cmp, ReaderPin: &pin, EnrollmentPauseRevision: &preflight.pauseRevision})
	if err != nil {
		t.Fatal(err)
	}
	const id = "ci_watch_11111111111111111111111111111111"
	exp := ReceiptTimestamp(time.Now().Add(time.Hour))
	multiConnectorExec(t, s, `INSERT INTO named_ci_watches(id,instance_id,project_id,worker_id,credential_id,identity_json,expires_at) VALUES(?,?,?,?,?,?,?)`, id, s.InstanceID(), p, "worker", "connector", string(body), exp)
	read, err := s.ReadNamedCIWatchStatus(ctx, scope, id, pin)
	if err != nil || read.ID != id || read.ExpiresAt != exp || read.SettledAt != nil {
		t.Fatalf("current owner cannot read pending status: %#v %v", read, err)
	}
	for _, unbound := range []Scope{otherWorker, otherProject} {
		if got, err := s.ReadNamedCIWatchStatus(ctx, unbound, id, pin); err == nil || got.ID != "" {
			t.Fatal("cross-binding status leaked")
		}
	}
	// Verify rollback after the exact receipt update and the notification
	// callback have both written, then verify one publication on replay.
	multiConnectorExec(t, s, "CREATE TABLE synthetic_completion_notice(stamp TEXT NOT NULL)")
	messages := 0
	var publishErr error
	publish := func(ctx context.Context, tx *sql.Tx, result NamedCIWatchCompletion) error {
		messages++
		if result.Identity != cmp || result.ProjectID != p || result.WorkerID != "worker" || result.WatchID != id {
			t.Fatalf("misbound completion: %#v", result)
		}
		if _, err := tx.ExecContext(ctx, "INSERT INTO synthetic_completion_notice VALUES(?)", result.SettledAt); err != nil {
			return err
		}
		return publishErr
	}
	var zeroProof reviewprovider.NamedWaitSuccess
	if got, err := s.commitNamedCIWatchCompletion(ctx, scope, id, pin, func(identity cimodel.NamedWatchIdentity) bool { _, ok := zeroProof.ConsumeExact(identity); return ok }, publish); err == nil || got.ID != "" || messages != 0 {
		t.Fatal("unsealed proof created a completion")
	}
	consume := func(got cimodel.NamedWatchIdentity) bool { return got == cmp }
	publishErr = errors.New("synthetic publisher failure")
	if got, err := s.commitNamedCIWatchCompletion(ctx, scope, id, pin, consume, publish); err == nil || got.ID != "" || messages != 1 {
		t.Fatal("failed publication escaped its receipt transaction")
	}
	var stamp sql.NullString
	var count int
	if err := s.DB().QueryRow("SELECT settled_at,(SELECT count(*) FROM synthetic_completion_notice) FROM named_ci_watches WHERE id=?", id).Scan(&stamp, &count); err != nil || stamp.Valid || count != 0 {
		t.Fatalf("receipt or notice survived rollback: %v %d %v", stamp, count, err)
	}
	publishErr = nil
	settled, err := s.commitNamedCIWatchCompletion(ctx, scope, id, pin, consume, publish)
	if err != nil || settled.SettledAt == nil || messages != 2 {
		t.Fatalf("fresh synthetic proof did not settle: %#v %v", settled, err)
	}
	replayed, err := s.commitNamedCIWatchCompletion(ctx, scope, id, pin, consume, publish)
	if err != nil || replayed.SettledAt == nil || *replayed.SettledAt != *settled.SettledAt || messages != 2 {
		t.Fatalf("replay mutated the original notice or receipt: %#v %v", replayed, err)
	}
	if err := s.DB().QueryRow("SELECT count(*) FROM synthetic_completion_notice WHERE stamp=?", *settled.SettledAt).Scan(&count); err != nil || count != 1 {
		t.Fatalf("notification did not preserve the exact receipt timestamp: %d %v", count, err)
	}
	multiConnectorExec(t, s, `INSERT INTO worker_pause_state VALUES(?, 'worker', 1, 1)`, p)
	if _, err := s.PreflightNamedCIWatchEnrollment(ctx, scope, pin); err == nil {
		t.Fatal("temporarily paused worker passed preflight")
	}
	multiConnectorExec(t, s, `UPDATE worker_pause_state SET revision=2,paused=0 WHERE project_id=? AND worker_id='worker'`, p)
	if _, err := s.ReadNamedCIWatchStatus(ctx, scope, id, pin); err == nil {
		t.Fatal("pause/unpause epoch retained old consent")
	}
	// Four pending rows from the original epoch remain physically present.
	// The original enrollment is pending; add three canonical retained rows.
	for _, staleID := range []string{
		"ci_watch_22222222222222222222222222222222",
		"ci_watch_33333333333333333333333333333333",
		"ci_watch_44444444444444444444444444444444",
	} {
		multiConnectorExec(t, s, `INSERT INTO named_ci_watches(id,instance_id,project_id,worker_id,credential_id,identity_json,expires_at) VALUES(?,?,?,?,?,?,?)`, staleID, s.InstanceID(), p, "worker", "connector", string(body), exp)
	}
	current, err := s.PreflightNamedCIWatchEnrollment(ctx, scope, pin)
	if err != nil {
		t.Fatal(err)
	}
	if !namedCIWatchPastPauseEpoch(string(body), current.pauseRevision) ||
		namedCIWatchPastPauseEpoch(string(body), preflight.pauseRevision) ||
		namedCIWatchPastPauseEpoch(string(body)+" ", current.pauseRevision) ||
		namedCIWatchPastPauseEpoch(`{"enrollment_pause_revision":0}`, current.pauseRevision) {
		t.Fatal("only a canonical older pause epoch can release a slot")
	}
	newWatch, err := s.enrollNamedCIWatch(ctx, scope, "fixture-current-enrollment", current, candidate, qualified, intent)
	if err != nil || newWatch.ID == "" || newWatch.ID == first.ID {
		t.Fatalf("a prior epoch blocked current enrollment: %#v %v", newWatch, err)
	}
	var kept int
	if err := s.DB().QueryRow("SELECT COUNT(*) FROM named_ci_watches WHERE instance_id=? AND settled_at IS NULL", s.InstanceID()).Scan(&kept); err != nil || kept != 5 {
		t.Fatalf("prior consent rows were not retained: %d %v", kept, err)
	}
	if _, err := s.ReadNamedCIWatchStatus(ctx, scope, first.ID, pin); err == nil {
		t.Fatal("released slot revived the old watch")
	}
	multiConnectorExec(t, s, `UPDATE grants SET can_write=0,can_manage=0 WHERE credential_id='connector' AND project_id=?`, p)
	if _, err := s.PreflightNamedCIWatchEnrollment(ctx, scope, pin); err == nil {
		t.Fatal("downgraded token passed preflight")
	}
	multiConnectorExec(t, s, `UPDATE grants SET can_write=1 WHERE credential_id='connector' AND project_id=?`, p)
	if _, err := s.PreflightNamedCIWatchEnrollment(ctx, scope, pin); err != nil {
		t.Fatalf("restored ordinary write access: %v", err)
	}
	multiConnectorExec(t, s, `INSERT INTO oauth_clients VALUES('synthetic-client','','none','Fake client','[]','2026-01-01T00:00:00Z')`)
	multiConnectorExec(t, s, `INSERT INTO oauth_grants VALUES('old-grant','synthetic-client','connector','synthetic-digest','','2026-01-01T00:00:00Z','2026-01-02T00:00:00Z','2026-01-01T00:00:00Z','2026-01-01T00:00:00Z',1)`)
	if _, err := s.PreflightNamedCIWatchEnrollment(ctx, scope, pin); err == nil {
		t.Fatal("revoked OAuth history was turned into static consent")
	}

}

func TestNamedCIWatchSweepCapacityRespectsDeadlineAndExistingReservations(t *testing.T) {
	now := time.Unix(1_800_000_000, 0).UTC()
	at := func(d time.Duration) sql.NullString {
		return sql.NullString{String: ReceiptTimestamp(now.Add(d)), Valid: true}
	}
	for _, c := range []struct {
		name     string
		ttl      time.Duration
		already  int
		earliest sql.NullString
		want     bool
	}{
		{"first minimum lifetime", 5 * time.Minute, 0, sql.NullString{}, true},
		{"second minimum lifetime", 5 * time.Minute, 1, at(time.Hour), true},
		{"minimum lifetime burst with enrollment contention", 5 * time.Minute, 2, at(time.Hour), false},
		{"fourth with old nominal headroom", 310 * time.Second, 3, at(time.Hour), false},
		{"fourth reaches expiry and is refused", 8 * time.Minute, 3, at(time.Hour), false},
		{"fourth watch with positive headroom", 8*time.Minute + time.Second, 3, at(time.Hour), true},
		{"earliest reservation reaches expiry and is refused", time.Hour, 3, at(8 * time.Minute), false},
		{"earliest reservation with positive headroom", time.Hour, 3, at(8*time.Minute + time.Second), true},
		{"long lifetime retains capacity", 3 * time.Hour, 63, at(3 * time.Hour), true},
		{"prior short reservation is protected", time.Hour, 4, at(5 * time.Minute), false},
		{"absent deadline is refused", time.Hour, 1, sql.NullString{}, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			if got := namedCIWatchHasSweepCapacity(now, now.Add(c.ttl), c.already, c.earliest); got != c.want {
				t.Fatalf("capacity = %v; want %v", got, c.want)
			}
		})
	}
}
