package reviewprovider

import (
	"encoding/json"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/core"
)

func TestNamedWaitHandoff(t *testing.T) {
	f := newCIObservationFixture(t, "merge")
	target := ciObservationTarget()
	request := namedWaitRequest{target: target, gate: "main", merge: candidateMerge,
		selector: CIMainJobSelector{WorkflowID: 30, Name: "test [linux]"}, run: 50, attempt: 2, checkName: "build", checkApp: 10, readerAccount: 112}
	exact := core.NamedCIWatchIdentity{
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
		Exact  core.NamedCIWatchIdentity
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
	for _, mutate := range []func(*core.NamedCIWatchIdentity){
		func(i *core.NamedCIWatchIdentity) { i.Repository += "x" },
		func(i *core.NamedCIWatchIdentity) { i.RepositoryID++ },
		func(i *core.NamedCIWatchIdentity) { i.PullNumber++ },
		func(i *core.NamedCIWatchIdentity) { i.HeadSHA = i.BaseSHA },
		func(i *core.NamedCIWatchIdentity) { i.BaseSHA = i.HeadSHA },
		func(i *core.NamedCIWatchIdentity) { i.MergeSHA = i.HeadSHA },
		func(i *core.NamedCIWatchIdentity) { i.BaseRef += "x" },
		func(i *core.NamedCIWatchIdentity) { i.GateRef += "x" },
		func(i *core.NamedCIWatchIdentity) { i.JobName += "x" },
		func(i *core.NamedCIWatchIdentity) { i.CheckName += "x" },
		func(i *core.NamedCIWatchIdentity) { i.WorkflowID++ },
		func(i *core.NamedCIWatchIdentity) { i.RunID++ },
		func(i *core.NamedCIWatchIdentity) { i.Attempt++ },
		func(i *core.NamedCIWatchIdentity) { i.JobID++ },
		func(i *core.NamedCIWatchIdentity) { i.CheckRunID++ },
		func(i *core.NamedCIWatchIdentity) { i.CheckSuiteID++ },
		func(i *core.NamedCIWatchIdentity) { i.CheckAppID++ },
		func(i *core.NamedCIWatchIdentity) { i.AccountID++ },
	} {
		wrong := exact
		mutate(&wrong)
		if _, ok := proof.ConsumeExact(wrong); ok {
			t.Fatalf("wrong retained identity qualified: %+v", wrong)
		}
	}
	var passed atomic.Int32
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		copy := proof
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
}
