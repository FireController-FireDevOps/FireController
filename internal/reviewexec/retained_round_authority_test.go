package reviewexec

import (
	"context"
	"database/sql"
	"strings"
	"testing"
	"time"

	"github.com/benhook1013/FireController/internal/reviewprovider"
)

func TestInstalledHostedIssuanceStampFencesOnlyTheBoundGrant(t *testing.T) {
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	exec := func(query string) {
		t.Helper()
		if _, err := db.ExecContext(t.Context(), query); err != nil {
			t.Fatal(err)
		}
	}
	exec(`CREATE TABLE review_round_operation_bindings (operation_id TEXT,project_id TEXT,pull_number INTEGER,channel TEXT,epoch INTEGER,grant_revision INTEGER)`)
	exec(`CREATE TABLE review_round_external_credits (batch_id TEXT,project_id TEXT,pull_number INTEGER,channel TEXT,epoch INTEGER,completed_at TEXT)`)
	exec(`INSERT INTO review_round_operation_bindings VALUES
	  ('review_operation_original','p',2,'hosted',1,1),('new','p',2,'hosted',1,1),('new-grant','p',2,'hosted',1,2),('other','q',2,'hosted',1,1)`)
	exec(`INSERT INTO review_round_external_credits VALUES
	  ('review_operation_original','p',2,'hosted',1,'2026-11-17T12:00:00.1Z'),
	  ('settlement','p',2,'hosted',1,'2026-11-17T12:00:02Z')`)
	const earlier = "2026-11-17T12:00:00Z"
	const boundary = "2026-11-17T12:00:00.1Z"
	const later = "2026-11-17T12:00:00.100000001Z"
	for _, test := range []struct{ op, at, want string }{
		{"new", earlier, boundary},
		{"new", later, later},
		{"new-grant", earlier, earlier},
		{"other", earlier, earlier},
		{"unbound", earlier, earlier},
	} {
		if got, err := installedLateHostedIssuanceStamp(t.Context(), db, test.op, test.at); err != nil || got != test.want {
			t.Fatalf("%+v: got %q, %v", test, got, err)
		}
	}
}

func TestInstalledV7RecoveryUsesPolicyAndCreditEventOrder(t *testing.T) {
	const before = "2026-11-17T11:59:59Z"
	const after = "2026-11-17T12:00:01Z"
	for _, scenario := range []struct {
		name           string
		closed         bool
		creditSequence int
		want           bool
	}{
		{"later grant does not reopen historical policy", true, 0, true},
		{"earlier exact credit proves capacity despite its later timestamp", false, 2, true},
		{"later credit does not fill historical capacity despite its earlier timestamp", false, 5, false},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			db, err := sql.Open("sqlite", ":memory:")
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			db.SetMaxOpenConns(1)
			exec := func(query string, args ...any) {
				t.Helper()
				if _, err := db.ExecContext(t.Context(), query, args...); err != nil {
					t.Fatal(err)
				}
			}
			exec(`CREATE TABLE events (sequence INTEGER PRIMARY KEY,project_id TEXT,event_type TEXT,resource_id TEXT,revision INTEGER,payload_json TEXT,created_at TEXT)`)
			exec(`CREATE TABLE review_operations (project_id TEXT,id TEXT,reason TEXT)`)
			exec(`CREATE TABLE review_round_changes (project_id TEXT,pull_number INTEGER,channel TEXT,epoch INTEGER,revision INTEGER,body_json TEXT)`)
			exec(`CREATE TABLE review_round_completions(project_id TEXT,pull_number INTEGER,channel TEXT,epoch INTEGER,ordinal INTEGER,evidence_id TEXT,completed_at TEXT)`)
			exec(`CREATE TABLE review_round_external_credits(project_id TEXT,pull_number INTEGER,channel TEXT,epoch INTEGER,ordinal INTEGER,batch_id TEXT,completed_at TEXT)`)
			exec(`INSERT INTO review_operations VALUES ('project','recovery','hosted_retained_evidence_recovered')`)
			old := RoundControl{ProjectID: "project", PullNumber: 2, Channel: "hosted", Configured: true, Revision: 1, Epoch: 1, Closed: scenario.closed, Maximum: 1, Taper: 2, ActorID: "actor", CreatedAt: before, UpdatedAt: before}
			new := old
			new.Revision, new.Closed, new.Maximum = 2, false, 2
			exec(`INSERT INTO review_round_changes VALUES ('project',2,'hosted',1,1,?),('project',2,'hosted',1,2,?)`, encodeRoundHistory(old, true), encodeRoundHistory(new, true))
			exec(`INSERT INTO events VALUES
			  (1,'project','reviews.rounds_configured','2/hosted',1,'{"pull_number":2,"channel":"hosted","revision":1}',?),
			  (3,'project','review.evidence.finalized','recovered-evidence',1,'{"finding":-1}','2026-11-17T12:00:00Z'),
			  (4,'project','reviews.rounds_configured','2/hosted',2,'{"pull_number":2,"channel":"hosted","revision":2}',?)`, before, before)
			if scenario.creditSequence != 0 {
				at := before
				if scenario.creditSequence == 2 {
					at = after
				}
				exec(`INSERT INTO review_round_external_credits VALUES ('project',2,'hosted',1,1,'settlement',?)`, at)
				exec(`INSERT INTO events VALUES (?,'project','reviews.external_hosted_settled','settlement',1,'{"pull_number":2,"round_counted":true,"run_ids":["run"]}',?)`, scenario.creditSequence, at)
			}
			got, err := installedV7RecoveryHadNoRound(t.Context(), db, "project", 2, 1, "recovery", "recovered-evidence", 3)
			if err != nil || got != scenario.want {
				t.Fatalf("historical no-credit proof=%v error=%v, want %v", got, err, scenario.want)
			}
		})
	}
}

type countedLateHostedQuery struct {
	EvidenceQuery
	queries int
}

func (q *countedLateHostedQuery) QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error) {
	q.queries++
	return q.EvidenceQuery.QueryContext(ctx, query, args...)
}

func TestLateHostedReplacementUsesFirstRecordedIssuance(t *testing.T) {
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	exec := func(statement string, args ...any) {
		t.Helper()
		if _, err := db.ExecContext(t.Context(), statement, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`CREATE TABLE review_operations (id TEXT, attempt_id TEXT, project_id TEXT, pull_number INTEGER DEFAULT 2, channel TEXT DEFAULT 'hosted', state TEXT, reason TEXT, updated_at TEXT)`)
	exec(`CREATE TABLE review_round_operation_bindings (operation_id TEXT, project_id TEXT, pull_number INTEGER, channel TEXT, epoch INTEGER, grant_revision INTEGER)`)
	exec(`CREATE TABLE review_execution_attempts (id TEXT, operation_id TEXT, project_id TEXT, external_id TEXT)`)
	exec(`CREATE TABLE review_execution_transitions (attempt_id TEXT, revision INTEGER, external_id TEXT, created_at TEXT, PRIMARY KEY(attempt_id,revision))`)
	exec(`INSERT INTO review_round_operation_bindings VALUES ('prior','project',2,'hosted',1,2)`)
	add := func(id, issued string, grant int) {
		exec(`INSERT INTO review_round_operation_bindings VALUES (?,'project',2,'hosted',1,?)`, id, grant)
		exec(`INSERT INTO review_operations(id,attempt_id,project_id) VALUES (?,?,'project')`, id, id+"-attempt")
		exec(`INSERT INTO review_execution_attempts VALUES (?,?,'project',?)`, id+"-attempt", id, id+"-trigger")
		exec(`INSERT INTO review_execution_transitions VALUES (?,1,'','2026-11-17T11:59:58Z')`, id+"-attempt")
		if issued != "" {
			exec(`INSERT INTO review_execution_transitions VALUES (?,2,?,?)`, id+"-attempt", id+"-trigger", issued)
			exec(`INSERT INTO review_execution_transitions VALUES (?,3,?,'2026-11-17T12:00:01Z')`, id+"-attempt", id+"-trigger")
		}
	}
	add("issued-after", "2026-11-17T12:00:00.100000001Z", 2)
	add("different-grant", "2026-11-17T11:59:59.1Z", 3)
	add("no-issuance-witness", "", 2)
	prior := Operation{ID: "prior", ProjectID: "project", PullNumber: 2, UpdatedAt: "2026-11-17T11:59:59Z"}
	const through = "2026-11-17T12:00:00.1Z"
	assertReplacement := func(want string) {
		t.Helper()
		if got, err := lateHostedReplacement(t.Context(), db, prior, 1, through); err != nil || got != want {
			t.Fatalf("replacement = %q, %v; want %q", got, err, want)
		}
	}
	assertReplacement("")
	add("later", "2026-11-17T12:00:00.000000001Z", 2)
	add("earliest", "2026-11-17T12:00:00Z", 2)
	assertReplacement("earliest")
	add("aaa-tied", "2026-11-17T12:00:00Z", 2)
	assertReplacement("aaa-tied")

	q := &countedLateHostedQuery{EvidenceQuery: db}
	assertMemo := func(memo lateHostedReplacementMemo, p Operation, want string, queries int) {
		t.Helper()
		got, err := memo.resolve(t.Context(), q, p, 1, through)
		if err != nil || got != want || q.queries != queries {
			t.Fatalf("replacement = %q, %v after %d queries; want %q after %d", got, err, q.queries, want, queries)
		}
	}
	memo := make(lateHostedReplacementMemo)
	assertMemo(memo, prior, "aaa-tied", 1)
	assertMemo(memo, prior, "aaa-tied", 1)

	// Absence is also a resolution; a different prior must stay independent.
	other := prior
	other.ID = "other"
	assertMemo(memo, other, "", 2)
	assertMemo(memo, other, "", 2)
	assertMemo(make(lateHostedReplacementMemo), prior, "aaa-tied", 3)
	assertMemo(nil, prior, "aaa-tied", 4)
	// An uncached lookup must complete even though validation gets only one
	// connection, and must not extend the exemption to a different operation.
	exec(`CREATE TABLE review_round_external_credits (batch_id TEXT, project_id TEXT, pull_number INTEGER, channel TEXT, epoch INTEGER, completed_at TEXT)`)
	exec(`INSERT INTO review_round_external_credits VALUES ('prior','project',2,'hosted',1,?)`, through)
	exec(`INSERT INTO review_operations(id,project_id,state,reason,updated_at) VALUES ('prior','project','cancelled','operator_abandoned_pending',?)`, prior.UpdatedAt)
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	memo = make(lateHostedReplacementMemo)
	for _, tc := range []struct {
		operation string
		want      bool
	}{{"aaa-tied", true}, {"later", false}} {
		if got, err := lateHostedCreditCoversReplacement(ctx, db, "project", 2, 1, tc.operation, memo); err != nil || got != tc.want {
			t.Fatalf("credit covers %s = %t, %v; want %t", tc.operation, got, err, tc.want)
		}
	}

}

func recordPartialRoundCapture(t *testing.T, f *attemptFixture, usable, exitProven bool) (string, string) {
	t.Helper()
	receipt := f.enqueue(t, attemptProject, "partial-round-op", "cli", 2, 1)
	roundBind(t, f, receipt.ID)
	a := f.start(t, attemptProject, receipt)
	anchor := attemptAnchor(attemptProject, 2)
	anchor.ParentSHA = anchor.BaseSHA
	var err error
	a, err = f.e.Admit(t.Context(), attemptProject, a.ID, a.Revision, anchor, "")
	if err != nil {
		t.Fatal(err)
	}
	finished := time.Now().UTC()
	if exitProven {
		if err := f.e.RecordCLIProcessExit(t.Context(), attemptProject, a.ID, finished); err != nil {
			t.Fatal(err)
		}
	}
	digest := strings.Repeat("12", 32)
	var findings []reviewprovider.ParsedFinding
	if usable {
		findings = []reviewprovider.ParsedFinding{{Title: "Retained finding", Detail: "Reviewed path", Severity: "high", Path: "checked.go"}}
	}
	evidence, err := f.e.RecordReviewEvidence(t.Context(), attemptProject, a.ID, ReviewEvidenceInput{
		CaptureID: "review_capture_" + digest[:32], CaptureSHA256: digest, CaptureBytes: 1024,
		StartedAt:      finished.Add(-time.Second).Format(time.RFC3339Nano),
		FinishedAt:     finished.Format(time.RFC3339Nano),
		ExpectedAnchor: anchor,
		Review:         reviewprovider.ParsedReview{Outcome: "failed", ReviewedFiles: []string{"checked.go"}, Findings: findings, ReportedFindings: 1},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = f.e.Advance(t.Context(), attemptProject, a.ID, a.Revision, "failed", "capture_retained", ""); err != nil {
		t.Fatal(err)
	}
	op, err := readOperation(t.Context(), f.store.DB(), attemptProject, receipt.ID)
	wantReason := "capture_retained"
	if usable && exitProven {
		wantReason = "coverage_partial"
	}
	if err != nil || op.State != "failed" || op.Reason != wantReason {
		t.Fatalf("live settlement = %+v, %v; want failed/%s", op, err, wantReason)
	}
	return receipt.ID, evidence.ID
}

func TestFinalizedUsablePartialKeepsFindingsWithoutSpendingRound(t *testing.T) {
	f := attemptProjectionFixture(t, true)
	roundGrant(t, f, 2, "cli", 0, 0, 1, "partial-round-grant")
	operation, evidence := recordPartialRoundCapture(t, f, true, true)
	var err error
	publish := func() {
		t.Helper()
		if _, err = f.e.PublishEvidence(t.Context(), attemptProject, evidence, cliPublicationPull(2)); err != nil {
			t.Fatal(err)
		}
	}
	publish()
	if got := roundRead(t, f, 2, "cli"); got.Used != 0 || roundPendingCount(t, f, 2, "cli") != 1 {
		t.Fatalf("usable partial must reserve but not credit the round: %+v", got)
	}
	_, err = f.e.Enqueue(t.Context(), f.scope(t, attemptProject, f.writer, false), "competing-partial-round-op", Request{
		ExpectedConfigurationRevision: 1, PullNumber: 2, Channel: "cli", HeadSHA: strings.Repeat("a", 40),
	})
	attemptCode(t, err, "review_round_capacity")
	adjudicationDecide(t, f, evidence, "settle-subset", 0, 0, "accepted")
	if got := roundRead(t, f, 2, "cli"); got.Used != 0 {
		t.Fatalf("unfinalized partial spent a round: %+v", got)
	}
	if _, err = f.e.FinalizeReviewEvidence(t.Context(), f.scope(t, attemptProject, f.writer, false), "finalize-subset", evidence, FinalizeReviewRequest{ExpectedRevision: adjudicationRevision(1)}); err != nil {
		t.Fatal(err)
	}
	publish()
	if got := roundRead(t, f, 2, "cli"); got.Used != 0 || got.Dry != 0 || roundPendingCount(t, f, 2, "cli") != 0 {
		t.Fatalf("settled partial round = %+v", got)
	}
	detail := cliPublicationDetail(t, f, 2, evidence)
	if !detail.Run.Finalized || detail.Run.Complete || detail.Run.Attributable || detail.Run.Accepted != 1 {
		t.Fatalf("partial archive facts = %+v", detail.Run)
	}
	if got := attemptCount(t, f.store, "SELECT count(*) FROM review_comparison_proofs WHERE operation_id=?", operation); got != 0 {
		t.Fatal("partial earned full comparison proof")
	}
	if err = ValidateRoundSnapshot(t.Context(), f.store.DB()); err != nil {
		t.Fatal(err)
	}
}

func TestDiagnosticPartialWithMismatchedFindingCountDoesNotReserveRound(t *testing.T) {
	f := attemptProjectionFixture(t, true)
	roundGrant(t, f, 2, "cli", 0, 0, 1, "diagnostic-round-grant")
	_, id := recordPartialRoundCapture(t, f, false, true)
	if got := roundPendingCount(t, f, 2, "cli"); got != 0 {
		t.Fatalf("diagnostic capture unexpectedly retained %d slots", got)
	}
	roundSnapshotValid(t, f)
	f.enqueue(t, attemptProject, "after-diagnostic", "cli", 2, 1)
	_, err := f.e.FinalizeReviewEvidence(t.Context(), f.scope(t, attemptProject, f.writer, false),
		"reject-diagnostic-finalization", id, FinalizeReviewRequest{ExpectedRevision: adjudicationRevision(0)})
	attemptCode(t, err, "review_conflict")
}

func TestUsableLookingPartialWithoutProcessExitStaysDiagnostic(t *testing.T) {
	f := attemptProjectionFixture(t, true)
	roundGrant(t, f, 2, "cli", 0, 0, 1, "missing-exit-round-grant")
	_, id := recordPartialRoundCapture(t, f, true, false)
	if got := roundPendingCount(t, f, 2, "cli"); got != 0 {
		t.Fatalf("unproven process exit retained %d slots", got)
	}
	_, err := f.e.FinalizeReviewEvidence(t.Context(), f.scope(t, attemptProject, f.writer, false),
		"reject-unproven-exit-finalization", id, FinalizeReviewRequest{ExpectedRevision: adjudicationRevision(0)})
	attemptCode(t, err, "review_conflict")
}

func TestInstalledV7PartialCreditRequiresSealedFinalization(t *testing.T) {
	f := attemptProjectionFixture(t, true)
	roundGrant(t, f, 2, "cli", 0, 0, 1, "legacy-partial-round-grant")
	operation, evidence := recordPartialRoundCapture(t, f, true, true)
	adjudicationDecide(t, f, evidence, "reject-legacy-subset", 0, 0, "rejected")
	if _, err := f.e.FinalizeReviewEvidence(t.Context(), f.scope(t, attemptProject, f.writer, false), "finalize-legacy-subset", evidence, FinalizeReviewRequest{ExpectedRevision: adjudicationRevision(1)}); err != nil {
		t.Fatal(err)
	}
	if got := roundRead(t, f, 2, "cli"); got.Used != 0 || got.Dry != 0 {
		t.Fatalf("new zero-accepted failed attempt supplied a dry round: %+v", got)
	}
	roundHook(t, f, func(ctx context.Context, tx *sql.Tx) error {
		at := stamp()
		if _, err := tx.ExecContext(ctx, `INSERT INTO review_round_completions(operation_id,evidence_id,project_id,pull_number,channel,epoch,ordinal,accepted,completed_at) VALUES(?,?,?,2,'cli',1,1,0,?)`, operation, evidence, attemptProject, at); err != nil {
			return err
		}
		c, err := readRoundRecord(ctx, tx, attemptProject, 2, "cli")
		if err != nil {
			return err
		}
		return writeRoundCompletionProgress(ctx, tx, &c, 0, at)
	})
	if err := ValidateRoundSnapshot(t.Context(), f.store.DB()); err == nil {
		t.Fatal("partial completion without installed boundary was accepted")
	}
	roundHook(t, f, func(ctx context.Context, tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `INSERT INTO metadata(key,value) SELECT ?,CAST(seq AS TEXT) FROM sqlite_sequence WHERE name='events'`, InstalledV7HostedCreditThroughKey)
		return err
	})
	roundSnapshotValid(t, f)
	if got := roundRead(t, f, 2, "cli"); got.Used != 1 || got.Dry != 1 {
		t.Fatalf("installed historical counters changed: %+v", got)
	}
}

func TestInstalledUncreditedHostedRecoveryKeepsFixIndependentOfCapacity(t *testing.T) {
	f := attemptProjectionFixture(t, true)
	roundGrant(t, f, 2, "hosted", 0, 0, 1, "installed-bound-grant")
	anchor := attemptAnchor(attemptProject, 2)
	anchor.ParentSHA = anchor.BaseSHA
	a := hostedAdmissionAttempt(t, f, "installed-recovery-op", "hosted", 1, anchor)
	a, err := f.e.Advance(t.Context(), attemptProject, a.ID, a.Revision, "active", "posted", "101")
	if err != nil {
		t.Fatal(err)
	}
	hosted, _, review := hostedEvidenceMetadataFixture()
	hosted.ObservedBaseSHA = anchor.ParentSHA
	for i := range review.Findings {
		review.Findings[i].Title = "Retained historical finding"
		review.Findings[i].Detail = "Synthetic archived source"
		review.Findings[i].Severity = "medium"
	}
	digest := strings.Repeat("3", 64)
	captured, err := f.e.RecordReviewEvidence(t.Context(), attemptProject, a.ID, ReviewEvidenceInput{
		CaptureID: "review_capture_" + digest[:32], CaptureSHA256: digest, CaptureBytes: 1024,
		StartedAt:      time.Now().Add(-2 * time.Second).UTC().Format(time.RFC3339Nano),
		FinishedAt:     time.Now().Add(-time.Second).UTC().Format(time.RFC3339Nano),
		ExpectedAnchor: anchor, Review: review, Hosted: hosted,
	})
	if err != nil {
		t.Fatal(err)
	}
	evidence := captured.ID
	if _, err := f.e.ConfigureRoundControl(t.Context(), f.scope(t, attemptProject, f.admin, true), "historical-closed",
		2, "hosted", RoundControlRequest{ExpectedRevision: adjudicationRevision(1), Action: "close"}); err != nil {
		t.Fatal(err)
	}
	adjudicationComplete(t, f, a)
	// Stage the historical uncredited finalization before installing the old
	// binding and its retained recovery witness below.
	roundHook(t, f, func(ctx context.Context, tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `DELETE FROM review_round_operation_bindings WHERE operation_id=?`, a.OperationID)
		return err
	})
	adjudicationDecide(t, f, evidence, "accept-for-later-fix", 0, 0, "accepted")
	adjudicationDecide(t, f, evidence, "reject-extra-one", 1, 1, "rejected")
	adjudicationDecide(t, f, evidence, "reject-extra-two", 2, 2, "rejected")
	body, err := f.e.FinalizeReviewEvidence(t.Context(), f.scope(t, attemptProject, f.writer, false),
		"historical-finalization", evidence, FinalizeReviewRequest{ExpectedRevision: adjudicationRevision(3)})
	adjudicationReceipt(t, body, err, evidence, "finalized", 4)
	// Reconstruct the installed row that the old writer could leave without
	// a native completion when the original recovery finalized in a closed lane.
	roundHook(t, f, func(ctx context.Context, tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `INSERT INTO review_round_operation_bindings VALUES(?, ?, 2, 'hosted', 1, 1)`, a.OperationID, attemptProject); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE review_operations SET reason='hosted_retained_evidence_recovered' WHERE id=?`, a.OperationID); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `INSERT INTO metadata(key,value) SELECT ?,CAST(seq AS TEXT) FROM sqlite_sequence WHERE name='events'`, InstalledV7HostedCreditThroughKey)
		return err
	})
	roundSnapshotValid(t, f)
	coverageFix(t, f, evidence, "report-installed-fix", 4, 0, "")
	if got := roundRead(t, f, 2, "hosted"); got.Used != 0 {
		t.Fatalf("historically uncredited recovery spent a round on fix: %+v", got)
	}
	if n := attemptCount(t, f.store, "SELECT count(*) FROM review_round_completions WHERE operation_id=?", a.OperationID); n != 0 {
		t.Fatal("historically uncredited recovery gained a native completion")
	}
	roundSnapshotValid(t, f)
}

func TestRoundPartialOccupancyStartsAtFailedLaneIndex(t *testing.T) {
	f := roundFixture(t)
	rows, err := f.store.DB().Query("EXPLAIN QUERY PLAN "+roundUnfinalizedPartialSQL, attemptProject, 2, 1, "", "")
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var id, parent, unused int
	var detail string
	if !rows.Next() {
		t.Fatalf("missing partial occupancy plan: %v", rows.Err())
	}
	if err := rows.Scan(&id, &parent, &unused, &detail); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(detail, "SEARCH o USING INDEX review_round_operations_scope") ||
		!strings.Contains(detail, "project_id=? AND pull_number=? AND channel=? AND state=? AND id>?") {
		t.Fatalf("partial occupancy must first search the failed lane, got %s", detail)
	}
	for rows.Next() {
		if err := rows.Scan(&id, &parent, &unused, &detail); err != nil {
			t.Fatal(err)
		}
		if strings.Contains(detail, "SCAN ") || strings.Contains(detail, "USE TEMP B-TREE") {
			t.Fatalf("unexpected scan or temporary sort: %s", detail)
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
}
