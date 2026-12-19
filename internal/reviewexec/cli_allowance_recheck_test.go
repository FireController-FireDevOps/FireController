package reviewexec

import (
	"testing"
	"time"
)

func TestCLIAllowanceExhaustionDoesNotCreateAttemptsForTenMinutes(t *testing.T) {
	f, denied, _, now := cliWaitFixture(t)
	if _, err := f.e.ScheduleCLICooldown(t.Context(), attemptProject, denied.ID, denied.Revision); err != nil {
		t.Fatal(err)
	}
	o := cliWaitRead(t, f, denied.OperationID)
	ended, err := cliExhaustionRecordedAt(t.Context(), f.store.DB(), Attempt{ID: denied.ID, Revision: denied.Revision + 1})
	if err != nil {
		t.Fatal(err)
	}
	effective := ended.Add(10 * time.Minute)
	if !cliWaitDue(t, o).Before(effective) {
		t.Fatal("test must distinguish persisted historical receipt from scheduling floor")
	}
	cliAllowanceReopen(t, f)
	f.e.schedulingNow = func() time.Time { return *now }
	if err := f.e.RecoverInterrupted(t.Context()); err != nil {
		t.Fatal(err)
	}
	d := &cliPoolTestDriver{engine: f.e}
	drivers := map[string]Driver{"test-capability": d}
	for _, offset := range []time.Duration{time.Minute, 2 * time.Minute, 5 * time.Minute, 10*time.Minute - time.Nanosecond} {
		*now = ended.Add(offset)
		if err := f.e.processNext(t.Context(), drivers); err != nil {
			t.Fatal(err)
		}
		if attempt, err := f.e.StartAttempt(t.Context(), attemptProject, o.ID); err != nil || attempt.ID != "" {
			t.Fatalf("early direct attempt at %s: %+v, %v", offset, attempt, err)
		}
	}
	if len(d.prepared) != 0 || len(d.dispatched) != 0 || attemptCount(t, f.store, "SELECT count(*) FROM review_execution_attempts") != 1 {
		t.Fatal("exhausted CLI login created another attempt before its recheck deadline")
	}
	*now = effective
	priorityPending(t, f, o.ID)
	if _, err := f.e.StartAttempt(t.Context(), attemptProject, o.ID); err != nil {
		t.Fatal(err)
	}
	if attemptCount(t, f.store, "SELECT count(*) FROM review_execution_attempts") != 2 {
		t.Fatal("exact cooldown expiry did not release the original request for one fresh attempt")
	}
}

func TestCLIAllowanceNewerFreshUnspentObservationEndsFallback(t *testing.T) {
	f := roundFixture(t)
	f.e.cliParallelLimit = 2
	f.configure(t, otherAttemptProject, "test-capability", 0, false)
	denied := f.start(t, attemptProject, f.enqueue(t, attemptProject, "exhausted-while-other-prepares", "cli", 2, 1))
	other := f.start(t, otherAttemptProject, f.enqueue(t, otherAttemptProject, "already-preparing-own-allowance", "cli", 2, 1))
	negative := CLIAllowanceObservation{
		Anchor: attemptAnchor(attemptProject, 2), ObservedAt: stamp(),
		Remaining: 0, Limit: 3, RollingWindowMS: 3600000, ChangedFiles: 2,
	}
	if err := f.e.RecordCLIExhaustion(t.Context(), attemptProject, denied.ID, denied.Revision, negative); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	f.e.schedulingNow = func() time.Time { return now }
	if _, err := f.e.ScheduleCLICooldown(t.Context(), attemptProject, denied.ID, denied.Revision); err != nil {
		t.Fatal(err)
	}
	positiveAt := time.Now().UTC()
	in := CLIAllowanceObservation{
		Anchor: attemptAnchor(otherAttemptProject, 2), ObservedAt: positiveAt.Format(time.RFC3339Nano),
		Remaining: 2, Limit: 3, RollingWindowMS: 3600000, ChangedFiles: 2,
	}
	if err := f.e.RecordCLIAllowance(t.Context(), otherAttemptProject, other.ID, other.Revision, in); err != nil {
		t.Fatal(err)
	}
	now = positiveAt.Add(time.Minute + time.Nanosecond)
	if attempt, err := f.e.StartAttempt(t.Context(), attemptProject, denied.OperationID); err != nil || attempt.ID != "" {
		t.Fatalf("a stale positive observation shortened the wait: %+v, %v", attempt, err)
	}
	now = positiveAt
	if operation, err := f.e.ReadOperation(t.Context(), f.scope(t, attemptProject, f.writer, false), denied.OperationID); err != nil || operation.Wait != nil {
		t.Fatalf("a superseded historical timer still appears as a live wait: %+v, %v", operation.Wait, err)
	}
	priorityPending(t, f, denied.OperationID)
	if attempt, err := f.e.StartAttempt(t.Context(), attemptProject, denied.OperationID); err != nil || attempt.ID == "" {
		t.Fatalf("a fresh newer unspent positive observation did not supersede the fallback: %+v, %v", attempt, err)
	}
}
