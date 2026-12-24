package reviewexec

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func restartedEngine(t *testing.T, f *attemptFixture, restartProof bool) *Engine {
	t.Helper()
	options := []EngineOption{WithNativeProjection()}
	if restartProof {
		options = append(options, WithRestartEndsCLIProcesses())
	}
	e, err := New(f.store, attemptCapabilities, options...)
	if err != nil {
		t.Fatal(err)
	}
	if err := e.RecoverInterrupted(t.Context()); err != nil {
		t.Fatal(err)
	}
	return e
}

func TestRestartSettlesInterruptedCLIWithoutCredit(t *testing.T) {
	for _, outcome := range []string{"", "failed"} {
		t.Run("evidence_"+outcome, func(t *testing.T) {
			var f *attemptFixture
			var a Attempt
			if outcome == "" {
				var input ReviewEvidenceInput
				f, a, input = evidenceFixture(t, "cli", false)
				input.ExpectedAnchor.ParentSHA = input.ExpectedAnchor.BaseSHA
				var err error
				if a, err = f.e.Admit(t.Context(), attemptProject, a.ID, a.Revision, input.ExpectedAnchor, ""); err != nil {
					t.Fatal(err)
				}
				markLaunched(t, f.e, a)
			} else {
				f, a, _ = cliPublicationFixture(t, 0, outcome)
			}
			f.e = restartedEngine(t, f, true)
			if attemptCount(t, f.store, `SELECT count(*) FROM review_execution_reservations WHERE attempt_id=? AND execution_ended_at<>''`, a.ID) != 1 {
				t.Fatal("restart did not free execution capacity")
			}
			pending, err := f.e.RestartedCLIAttempts(t.Context(), "test-capability", "")
			if err != nil || len(pending) != 1 || pending[0].AttemptID != a.ID || pending[0].HasEvidence != (outcome != "") {
				t.Fatal("restarted attempt not listed", pending, err)
			}
			settled, err := f.e.SettleRestartedCLI(t.Context(), pending[0])
			if err != nil || settled.State != "failed" {
				t.Fatal("settlement failed", settled, err)
			}
			if attemptCount(t, f.store, `SELECT count(*) FROM review_execution_reservations WHERE attempt_id=?`, a.ID) != 0 {
				t.Fatal("PR reservation retained")
			}
			if attemptCount(t, f.store, `SELECT count(*) FROM review_operations WHERE attempt_id=? AND state='failed' AND reason='cli_restart_settled'`, a.ID) != 1 {
				t.Fatal("operation not settled")
			}
			want := 0
			if outcome != "" {
				want = 1
			}
			if attemptCount(t, f.store, `SELECT count(*) FROM review_execution_evidence WHERE attempt_id=?`, a.ID) != want {
				t.Fatal("evidence changed")
			}
			if _, err := f.e.SettleRestartedCLI(t.Context(), pending[0]); err == nil {
				t.Fatal("replayed settlement accepted")
			}
		})
	}
}

func TestRestartKeepsCompletedAndUnprovenCLI(t *testing.T) {
	f, a, _ := cliPublicationFixture(t, 0, "completed")
	f.e = restartedEngine(t, f, true)
	pending, err := f.e.RestartedCLIAttempts(t.Context(), "test-capability", "")
	if err != nil || len(pending) != 0 {
		t.Fatal("complete result offered for failure settlement", pending, err)
	}
	if _, err := f.e.SettleRestartedCLI(t.Context(), RestartedCLIAttempt{ProjectID: a.ProjectID, AttemptID: a.ID, Revision: a.Revision + 1}); err == nil {
		t.Fatal("complete result settled as failed")
	}

	g, b, _ := cliPublicationFixture(t, 0, "failed")
	g.e = restartedEngine(t, g, false)
	if attemptCount(t, g.store, `SELECT count(*) FROM review_execution_reservations WHERE attempt_id=? AND execution_ended_at=''`, b.ID) != 1 {
		t.Fatal("capacity released without restart proof")
	}
	pending, err = g.e.RestartedCLIAttempts(t.Context(), "test-capability", "")
	if err != nil || len(pending) != 0 {
		t.Fatal("unproven restart listed", pending, err)
	}
}

// A daemon that cancelled its own dispatch records the runner's exit receipt
// before the attempt becomes supervisor-interrupted. That receipt, not the
// restart topology, lets recovery settle it without credit.
func TestRunnerExitSettlesSupervisorInterruptedCLIWithoutRestartProof(t *testing.T) {
	f, a, _ := cliPublicationFixture(t, 0, "failed")
	var err error
	if a, err = f.e.Advance(t.Context(), a.ProjectID, a.ID, a.Revision, "uncertain", "supervisor_interrupted", ""); err != nil {
		t.Fatal(err)
	}
	if pending, err := f.e.RestartedCLIAttempts(t.Context(), "test-capability", ""); err != nil || len(pending) != 0 {
		t.Fatal("unproven exit listed", pending, err)
	}
	ended := recordedExit(t, f, a)
	if err := f.e.RecordCLIProcessExit(t.Context(), a.ProjectID, a.ID, ended); err != nil {
		t.Fatal(err)
	}
	f.e = restartedEngine(t, f, false)
	if attemptCount(t, f.store, `SELECT count(*) FROM review_execution_reservations WHERE attempt_id=? AND execution_ended_at=?`, a.ID, ended.UTC().Format(time.RFC3339Nano)) != 1 {
		t.Fatal("restart without process-end authority changed the retained exit")
	}
	pending, err := f.e.RestartedCLIAttempts(t.Context(), "test-capability", "")
	if err != nil || len(pending) != 1 || pending[0].AttemptID != a.ID || !pending[0].HasEvidence {
		t.Fatal("runner-proven exit not listed", pending, err)
	}
	if settled, err := f.e.SettleRestartedCLI(t.Context(), pending[0]); err != nil || settled.State != "failed" {
		t.Fatal("settlement failed", settled, err)
	}
	if attemptCount(t, f.store, `SELECT count(*) FROM review_operations WHERE attempt_id=? AND state='failed' AND reason='cli_restart_settled'`, a.ID) != 1 || attemptCount(t, f.store, `SELECT count(*) FROM review_execution_reservations WHERE attempt_id=?`, a.ID) != 0 {
		t.Fatal("operation not settled or PR reservation retained")
	}
	if attemptCount(t, f.store, `SELECT count(*) FROM review_execution_evidence WHERE attempt_id=?`, a.ID) != 1 {
		t.Fatal("retained evidence was removed during settlement")
	}
	if attemptCount(t, f.store, `SELECT count(*) FROM review_round_completions`) != 0 {
		t.Fatal("runner-proven failure earned review credit")
	}

	// Operator-owned interruption classes keep their manual settlement path.
	g, b, _ := cliPublicationFixture(t, 0, "failed")
	if b, err = g.e.Advance(t.Context(), b.ProjectID, b.ID, b.Revision, "uncertain", "execution_interrupted", ""); err != nil {
		t.Fatal(err)
	}
	if err := g.e.RecordCLIProcessExit(t.Context(), b.ProjectID, b.ID, recordedExit(t, g, b)); err != nil {
		t.Fatal(err)
	}
	if pending, err := g.e.RestartedCLIAttempts(t.Context(), "test-capability", ""); err != nil || len(pending) != 0 {
		t.Fatal("execution_interrupted listed for automatic settlement", pending, err)
	}
}

func recordedExit(t *testing.T, f *attemptFixture, a Attempt) time.Time {
	t.Helper()
	var activeAt string
	if err := f.store.DB().QueryRow(`SELECT created_at FROM review_execution_transitions WHERE attempt_id=? AND state='active' ORDER BY revision LIMIT 1`, a.ID).Scan(&activeAt); err != nil {
		t.Fatal(err)
	}
	admitted, valid := attemptRecordedTime(activeAt)
	if !valid {
		t.Fatal("invalid fixture admission timestamp", activeAt)
	}
	ended := admitted.Add(time.Second)
	f.e.attemptNow = func() time.Time { return ended }
	return ended
}

func TestUnreadableCLISettlementRequiresExitAndPreservesCustody(t *testing.T) {
	for _, mode := range []string{"restart", "retention", "unknown-exit", "stale", "retained-evidence", "audit-failure"} {
		t.Run(mode, func(t *testing.T) {
			f, a, input := evidenceFixture(t, "cli", true)
			if mode == "retained-evidence" {
				if _, err := f.e.RecordReviewEvidence(t.Context(), a.ProjectID, a.ID, input); err != nil {
					t.Fatal(err)
				}
			}
			at := recordedExit(t, f, a)
			if mode != "unknown-exit" {
				if err := f.e.RecordCLIProcessExit(t.Context(), a.ProjectID, a.ID, at); err != nil {
					t.Fatal(err)
				}
			}
			reason := "supervisor_interrupted"
			if mode == "retention" {
				reason = "capture_retention_failed"
			}
			a, err := f.e.Advance(t.Context(), a.ProjectID, a.ID, a.Revision, "uncertain", reason, "")
			if err != nil {
				t.Fatal(err)
			}
			expected := a
			if mode == "stale" {
				expected.Revision--
			}
			if mode == "audit-failure" {
				admissionSQL(t, f, `CREATE TRIGGER unreadable_audit_failure BEFORE INSERT ON events WHEN NEW.event_type='review.cli_capture_unreadable' BEGIN SELECT RAISE(ABORT,'fixture event failure'); END`)
			}
			if _, err := f.e.Advance(t.Context(), a.ProjectID, a.ID, a.Revision, "failed", cliUnreadableSettlementReason, ""); err == nil {
				t.Fatal("unguarded advance manufactured a settlement")
			}
			before := evidenceState(t, f, a)
			digest := strings.Repeat("a", 64)
			got, err := f.e.SettleUnreadableCLI(t.Context(), "test-capability", expected, digest, 12, CLICaptureInvalidJSON)
			if mode != "restart" && mode != "retention" {
				if err == nil || evidenceState(t, f, a) != before || attemptCount(t, f.store, `SELECT count(*) FROM events WHERE event_type='review.cli_capture_unreadable'`) != 0 {
					t.Fatal("unproven settlement changed retained state", got, err)
				}
				return
			}
			if err != nil || got.State != "failed" || got.Revision != a.Revision+1 || *got.Anchor != *a.Anchor ||
				attemptCount(t, f.store, `SELECT count(*) FROM review_execution_reservations WHERE attempt_id=?`, a.ID) != 0 ||
				attemptCount(t, f.store, `SELECT count(*) FROM review_execution_evidence WHERE attempt_id=?`, a.ID) != 0 ||
				attemptCount(t, f.store, `SELECT count(*) FROM review_round_completions`) != 0 {
				t.Fatal("settlement did not release only the original hold", got, err)
			}
			var payload string
			var audit struct {
				OperationID string `json:"operation_id"`
				Anchor      Anchor `json:"anchor"`
				EndedAt     string `json:"execution_ended_at"`
				SHA256      string `json:"capture_sha256"`
				Bytes       int64  `json:"capture_bytes"`
				Refusal     string `json:"refusal"`
			}
			if err := f.store.DB().QueryRow(`SELECT payload_json FROM events WHERE event_type='review.cli_capture_unreadable' AND project_id=? AND resource_id=? AND revision=?`, a.ProjectID, a.ID, got.Revision).Scan(&payload); err != nil ||
				json.Unmarshal([]byte(payload), &audit) != nil || audit.OperationID != a.OperationID || audit.Anchor != *a.Anchor ||
				audit.EndedAt != at.Format(time.RFC3339Nano) || audit.SHA256 != digest || audit.Bytes != 12 || audit.Refusal != string(CLICaptureInvalidJSON) {
				t.Fatal("missing exact custody audit", payload, err)
			}
			if released, err := ReleaseCLICaptures(t.Context(), f.store, []string{a.ID}, at.Add(32*24*time.Hour)); err != nil || len(released) != 0 {
				t.Fatal("aged capture became eligible for deletion", released, err)
			}
			if _, err := f.e.SettleUnreadableCLI(t.Context(), "test-capability", expected, digest, 12, CLICaptureInvalidJSON); err == nil ||
				attemptCount(t, f.store, `SELECT count(*) FROM events WHERE event_type='review.cli_capture_unreadable'`) != 1 {
				t.Fatal("stale replay duplicated settlement", err)
			}
		})
	}
}
