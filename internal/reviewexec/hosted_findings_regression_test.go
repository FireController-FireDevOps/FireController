package reviewexec

import (
	"testing"
)

func TestMalformedCLICooldownDonorIsAccountLocal(t *testing.T) {
	f, a, _, _ := cliWaitFixture(t)
	if _, err := f.e.ScheduleCLICooldown(t.Context(), attemptProject, a.ID, a.Revision); err != nil {
		t.Fatal(err)
	}
	timerControl(t, f, a.OperationID, "cancel", "cancel-malformed-donor")
	same := f.enqueue(t, attemptProject, "same-account-candidate", "cli", 4, 1)
	f.configure(t, otherAttemptProject, "other-account", 0, false)
	healthy := f.enqueue(t, otherAttemptProject, "healthy-account", "cli", 2, 1)
	// Simulate retained corruption without relaxing ordinary runtime writes.
	conn, err := f.store.DB().Conn(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	for _, statement := range []string{"PRAGMA ignore_check_constraints=ON", "UPDATE review_operations SET allow_out_of_order=2 WHERE id='" + a.OperationID + "'", "PRAGMA ignore_check_constraints=OFF"} {
		if _, err := conn.ExecContext(t.Context(), statement); err != nil {
			t.Fatal(err)
		}
	}
	conn.Close()
	operations, err := f.e.pending(t.Context())
	if err != nil {
		t.Fatal("damaged donor stopped independent scan", err)
	}
	found := false
	for _, o := range operations {
		if o.ID == same.ID {
			t.Fatal("damaged account admitted")
		}
		if o.ID == healthy.ID {
			found = true
		}
	}
	if !found {
		t.Fatal("healthy account hidden")
	}
}
