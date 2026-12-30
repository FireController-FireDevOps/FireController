package reviewexec

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func storedLimitRunNext(t *testing.T, f *attemptFixture) bool {
	t.Helper()
	reader := &refreshTestReader{}
	worked, err := f.e.runNext(t.Context(), map[string]TargetReader{"test-capability": reader, "other-account": reader})
	if err != nil {
		t.Fatal(err)
	}
	return worked
}

// A walk queued while another lane records a GitHub limit for its login stays
// queued without spending a retry, lets unrelated walks go first and runs once
// the limit has passed. Logins are matched by credential, not by capability.
func TestStoredLimitSkipsWalkBeforeClaim(t *testing.T) {
	f := selectionFixture(t)
	now := time.Now().UTC()
	f.e.schedulingNow = func() time.Time { return now }
	zero := int64(0)
	seedLegacyExecutionConfiguration(t, f, otherAttemptProject, "config-exec-project-two-0", Configuration{ExpectedRevision: &zero, CapabilityID: "other-account", Mode: "independent", Queue: []int64{2, 4}, Channels: []string{"cli", "hosted"}})
	blocked, _ := selectionEnqueue(t, f, "blocked-walk", "hosted", nil)
	raw, err := f.e.EnqueueRun(t.Context(), selectionScope(t, f, otherAttemptProject, f.other, "write"), "unrelated-walk", RunRequest{Channel: "hosted"})
	if err != nil {
		t.Fatal(err)
	}
	unrelated := receiptID(t, raw)
	shared, rotated := strings.Repeat("a", 64), strings.Repeat("b", 64)

	// Two capabilities share one credential: a limit recorded through either
	// holds both, before either walk is claimed.
	f.e.sourceReadGroups = map[string]string{"test-capability": shared, "other-account": shared}
	reset := now.Add(20 * time.Minute)
	if err := f.e.recordSourceLimit(t.Context(), "other-account", reset); err != nil {
		t.Fatal(err)
	}
	if storedLimitRunNext(t, f) {
		t.Fatal("a walk was claimed during its login's limit")
	}
	queuedAt := func(id string, want int64) {
		t.Helper()
		var state string
		var revision int64
		if err := f.store.DB().QueryRow(`SELECT state,revision FROM review_selections WHERE id=?`, id).Scan(&state, &revision); err != nil || state != "queued" || revision != want {
			t.Fatal("the waiting walk moved or spent a retry", id, state, revision, err)
		}
	}
	queuedAt(blocked.ID, 1)
	queuedAt(unrelated, 1)

	// A rotated credential is a different login: its walk goes ahead.
	f.e.sourceReadGroups["other-account"] = rotated
	if !storedLimitRunNext(t, f) {
		t.Fatal("the unrelated walk did not run")
	}
	var state string
	if err := f.store.DB().QueryRow(`SELECT state FROM review_selections WHERE id=?`, unrelated).Scan(&state); err != nil || state == "queued" {
		t.Fatal("the unrelated walk was not claimed", state, err)
	}
	if storedLimitRunNext(t, f) {
		t.Fatal("the limited walk ran early")
	}
	queuedAt(blocked.ID, 1)

	now = reset
	selectionNext(t, f, &refreshTestReader{})
	if got := selectionRead(t, f, blocked.ID); got.State == "queued" || got.Reason == "source_rate_limited" {
		t.Fatal("the walk did not run after the limit", got)
	}
}

// A retained Hosted continuation receipt waits the same way and keeps its one
// selection; the wait grants no new receipt.
func TestStoredLimitKeepsContinuationReceipt(t *testing.T) {
	f, _, now := continuationFixture(t)
	*now = now.Add(hostedContinuationDelay)
	schedulingGenerate(t, f, true)
	c := readContinuationTest(t, f)
	if c.Selection == "" || c.Child != "" {
		t.Fatal(c)
	}
	reset := now.Add(20 * time.Minute)
	if err := f.e.recordSourceLimit(t.Context(), "test-capability", reset); err != nil {
		t.Fatal(err)
	}
	if worked, err := f.e.runNext(t.Context(), map[string]TargetReader{"test-capability": &refreshTestReader{}}); err != nil || worked {
		t.Fatal("the continuation was claimed during the limit", worked, err)
	}
	if got := selectionRead(t, f, c.Selection); got.State != "queued" || got.Revision != 1 {
		t.Fatal("the continuation's walk moved or spent a retry", got)
	}
	*now = reset
	selectionNext(t, f, &refreshTestReader{})
	after := readContinuationTest(t, f)
	if after.Selection != c.Selection || after.Child == "" {
		t.Fatal("the continuation did not run on its own receipt", after, selectionRead(t, f, c.Selection))
	}
	if n := attemptCount(t, f.store, `SELECT count(*) FROM review_hosted_continuations`); n != 1 {
		t.Fatal("the wait granted a new receipt", n)
	}
}

func receiptID(t *testing.T, raw []byte) string {
	t.Helper()
	var r Receipt
	if json.Unmarshal(raw, &r) != nil || r.ID == "" {
		t.Fatal("bad receipt", string(raw))
	}
	return r.ID
}
