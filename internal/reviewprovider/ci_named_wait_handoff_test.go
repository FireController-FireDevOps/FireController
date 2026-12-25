package reviewprovider

import (
	"encoding/json"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/cimodel"
)

func TestNamedWaitHandoff(t *testing.T) {
	f := newCIObservationFixture(t, "merge")
	target := ciObservationTarget()
	request := namedWaitRequest{target: target, gate: "main", merge: candidateMerge,
		selector: CIMainJobSelector{WorkflowID: 30, Name: "test [linux]"}, run: 50, attempt: 2, checkName: "build", checkApp: 10, readerAccount: 112}
	exact := cimodel.NamedWatchIdentity{
		Repository: target.Repository, RepositoryID: target.RepositoryID, PullNumber: target.PullNumber,
		HeadSHA: target.HeadSHA, BaseSHA: target.BaseSHA, BaseRef: target.BaseRef, MergeSHA: candidateMerge, GateRef: "main",
		WorkflowID: 30, JobName: "test [linux]", RunID: 50, Attempt: 2, JobID: 70, CheckName: "build",
		CheckRunID: 1070, CheckSuiteID: 40, CheckAppID: 10, AccountID: 112,
	}
	var zero NamedWaitSuccess
	if _, ok := zero.ConsumeExact(exact); ok {
		t.Fatal("zero qualified")
	}
	// Wire-looking success and caller-supplied facts cannot materialize the
	// private witness. The API has no conversion from a diagnostic receipt.
	var decoded NamedWaitSuccess
	raw, err := json.Marshal(struct {
		Status string
		Exact  cimodel.NamedWatchIdentity
	}{"success", exact})
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatal(err)
	}
	if _, ok := decoded.ConsumeExact(exact); ok {
		t.Fatal("decoded success qualified")
	}
	proof, ok, err := f.g.observeSuccessfulNamedWait(t.Context(), request, namedWaitIdentity{70, 1070, 40})
	if err != nil || !ok {
		t.Fatalf("no exact proof: %v", err)
	}
	for _, proofTime := range []time.Time{time.Now().Add(-namedWaitHandoffMaxAge), time.Now().Add(time.Hour), {}} {
		// Only the in-package test can replace time on the private witness.
		invalid := NamedWaitSuccess{witness: &namedWaitSuccessWitness{exact: proof.witness.exact, observedAt: proofTime}}
		if _, ok := invalid.ConsumeExact(exact); ok {
			t.Fatalf("invalid observation time qualified: %s", proofTime)
		}
	}
	synctest.Test(t, func(t *testing.T) {
		// Start a fresh single-use witness on the bubble's virtual clock.
		fresh := NamedWaitSuccess{witness: &namedWaitSuccessWitness{
			exact: proof.witness.exact, observedAt: time.Now(),
		}}
		for _, mutate := range []func(*cimodel.NamedWatchIdentity){
			func(i *cimodel.NamedWatchIdentity) { i.Repository += "x" },
			func(i *cimodel.NamedWatchIdentity) { i.RepositoryID++ },
			func(i *cimodel.NamedWatchIdentity) { i.PullNumber++ },
			func(i *cimodel.NamedWatchIdentity) { i.HeadSHA = i.BaseSHA },
			func(i *cimodel.NamedWatchIdentity) { i.BaseSHA = i.HeadSHA },
			func(i *cimodel.NamedWatchIdentity) { i.MergeSHA = i.HeadSHA },
			func(i *cimodel.NamedWatchIdentity) { i.BaseRef += "x" },
			func(i *cimodel.NamedWatchIdentity) { i.GateRef += "x" },
			func(i *cimodel.NamedWatchIdentity) { i.JobName += "x" },
			func(i *cimodel.NamedWatchIdentity) { i.CheckName += "x" },
			func(i *cimodel.NamedWatchIdentity) { i.WorkflowID++ },
			func(i *cimodel.NamedWatchIdentity) { i.RunID++ },
			func(i *cimodel.NamedWatchIdentity) { i.Attempt++ },
			func(i *cimodel.NamedWatchIdentity) { i.JobID++ },
			func(i *cimodel.NamedWatchIdentity) { i.CheckRunID++ },
			func(i *cimodel.NamedWatchIdentity) { i.CheckSuiteID++ },
			func(i *cimodel.NamedWatchIdentity) { i.CheckAppID++ },
			func(i *cimodel.NamedWatchIdentity) { i.AccountID++ },
		} {
			wrong := exact
			mutate(&wrong)
			if _, ok := fresh.ConsumeExact(wrong); ok {
				t.Fatalf("wrong retained identity qualified: %+v", wrong)
			}
		}
		var passed atomic.Int32
		var wg sync.WaitGroup
		for i := 0; i < 8; i++ {
			copy := fresh
			wg.Go(func() {
				if got, ok := copy.ConsumeExact(exact); ok {
					if got != exact {
						t.Errorf("extracted wrong identity: %+v", got)
					}
					passed.Add(1)
				}
			})
		}
		wg.Wait()
		if n := passed.Load(); n != 1 {
			t.Fatalf("successful consumes=%d; want one", n)
		}
	})
}

func TestClaimFreshNamedWaitChecksAgeAfterClaim(t *testing.T) {
	for _, tc := range []struct {
		name string
		age  time.Duration
		want bool
	}{
		{"fresh", namedWaitHandoffMaxAge - time.Nanosecond, true},
		{"expires at claim", namedWaitHandoffMaxAge, false},
		{"future observation", -time.Nanosecond, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var used atomic.Bool
			observed := time.Unix(100, 0)
			got := claimFreshNamedWait(&used, observed, func(at time.Time) time.Duration {
				if at != observed {
					t.Fatalf("clock received %v; want %v", at, observed)
				}
				// An age sample before claim appears fresh. At/after claim,
				// time advances to the test's actual boundary.
				if !used.Load() {
					return 0
				}
				return tc.age
			})
			if got != tc.want || !used.Load() {
				t.Fatalf("claim accepted=%t used=%t; want accepted=%t and used", got, used.Load(), tc.want)
			}
			if claimFreshNamedWait(&used, observed, func(time.Time) time.Duration {
				t.Fatal("second claim consulted clock")
				return 0
			}) {
				t.Fatal("second claim reused witness")
			}
		})
	}
}

func TestNamedWaitRegistrationConsumeExact(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		exact := cimodel.NamedWatchIdentity{JobID: 42}
		mismatch := cimodel.NamedWatchIdentity{JobID: 43}
		proof := NamedWaitRegistration{&namedWaitRegistrationWitness{exact: exact, at: time.Now()}}
		if proof.ConsumeExact(mismatch) || proof.witness.used.Load() {
			t.Fatal("mismatched identity consumed the witness")
		}
		var passed atomic.Int32
		var wg sync.WaitGroup
		for range 8 {
			copy := proof
			wg.Go(func() {
				if copy.ConsumeExact(exact) {
					passed.Add(1)
				}
			})
		}
		wg.Wait()
		if n := passed.Load(); n != 1 {
			t.Fatalf("successful registration claims=%d; want one", n)
		}
	})
}

func TestNamedWaitHandoffBeforeReturn(t *testing.T) {
	stamp := time.Unix(123, 0)
	for _, tt := range []struct {
		age   time.Duration
		fresh bool
	}{
		{-time.Nanosecond, false},
		{0, true},
		{namedWaitHandoffMaxAge - time.Nanosecond, true},
		{namedWaitHandoffMaxAge, false},
		{namedWaitHandoffMaxAge + time.Nanosecond, false},
	} {
		err := namedWaitHandoffErr(stamp, func(got time.Time) time.Duration {
			if got != stamp {
				t.Fatal("handoff timing did not use the original sample")
			}
			return tt.age
		})
		if tt.fresh {
			if err != nil {
				t.Fatal(err)
			}
		} else {
			refusal, ok := err.(*Error)
			if !ok || refusal.Code != "provider_unavailable" || refusal.Status != 503 || refusal.OutcomeUnknown {
				t.Fatalf("age %s: want retryable currentness refusal, got %v", tt.age, err)
			}
		}
	}
	if err := namedWaitHandoffErr(time.Time{}, func(time.Time) time.Duration {
		t.Fatal("missing sample must not consult the elapsed clock")
		return 0
	}); err == nil {
		t.Fatal("missing sample was accepted")
	}
}
