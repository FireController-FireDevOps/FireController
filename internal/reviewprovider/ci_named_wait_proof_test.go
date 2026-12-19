package reviewprovider

import (
	"strings"
	"testing"
	"time"
)

func namedWaitProofFixture(finished bool, offset time.Duration) (CIObservation, namedWaitRequest) {
	start := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	now := start.Add(2*time.Minute + offset)
	target := CITarget{Repository: "owner/repo", RepositoryID: 20, PullNumber: 7, HeadSHA: strings.Repeat("a", 40), BaseSHA: strings.Repeat("b", 40), BaseRef: "main"}
	p := namedWaitRequest{target: target, gate: "main", merge: strings.Repeat("c", 40), selector: CIMainJobSelector{WorkflowID: 30, Name: "test [linux]"}, run: 50, attempt: 2, checkName: "build", checkApp: 10, readerAccount: 112}
	state, conclusion, end := "in_progress", "", time.Time{}
	if finished {
		state, conclusion, end = "completed", "success", start.Add(time.Minute)
	}
	run := ActionsHeadRun{namedPull: namedRunPull{target.PullNumber, target.RepositoryID, target.HeadSHA, target.BaseSHA, target.BaseRef}, ID: 50, CheckSuiteID: 40, WorkflowID: 30, RunNumber: 7, RunAttempt: 2, RepositoryID: 20, Repository: target.Repository, HeadSHA: target.HeadSHA, Event: "pull_request", Status: state, Conclusion: conclusion, CreatedAt: start, UpdatedAt: start.Add(90 * time.Second)}
	job := ActionsJob{ID: 70, CheckRunID: 1070, Name: p.selector.Name, HeadSHA: target.HeadSHA, Status: state, Conclusion: conclusion, StartedAt: start, CompletedAt: end}
	check := CICheckRun{ID: 1070, SuiteID: 40, AppID: 10, Name: p.checkName, HeadSHA: target.HeadSHA, Status: state, Conclusion: conclusion, StartedAt: start, CompletedAt: end}
	return CIObservation{Target: target, SelectedCommitSHA: target.HeadSHA, Selection: "head", ObservedAt: now,
		Candidate: &CICandidate{State: "complete", Repository: target.Repository, RepositoryID: 20, PullNumber: 7, HeadSHA: target.HeadSHA, BaseSHA: target.BaseSHA, BaseRef: "main", MergeSHA: p.merge, MergeState: "verified", MergeBaseParentSHA: target.BaseSHA, ObservedAt: now},
		Authority: RequiredCheckAuthority{State: "complete", Repository: target.Repository, Branch: "main", ObservedAt: now, Checks: []RequiredCheck{{Context: "required workflow validator", AppID: 10}}},
		Results:   &CIResultInventory{Repository: target.Repository, HeadSHA: target.HeadSHA, ObservedAt: now, Checks: []CICheckRun{check}, Statuses: []CICommitStatus{}},
		Actions:   &ActionsHeadInventory{Repository: target.Repository, RepositoryID: 20, HeadSHA: target.HeadSHA, ObservedAt: now, Runs: []ActionsHeadRun{run}},
		Attempts:  []ActionsAttempt{{State: "complete", Repository: target.Repository, RepositoryID: 20, HeadSHA: target.HeadSHA, CheckSuiteID: 40, RunID: 50, WorkflowID: 30, RunAttempt: 2, RunNumber: 7, Event: "pull_request", Status: state, Conclusion: conclusion, ObservedAt: now, Jobs: []ActionsJob{job}}},
	}, p
}

func TestNamedWaitProofSeparatesRegistrationAndSettlement(t *testing.T) {
	active, p := namedWaitProofFixture(false, 0)
	active2, _ := namedWaitProofFixture(false, time.Second)
	proof, ok := qualifyActiveNamedWait(active, active2, p)
	if !ok || proof.identity != (namedWaitIdentity{job: 70, check: 1070, suite: 40}) {
		t.Fatal("exact active evidence refused")
	}
	if _, ok := qualifyActiveNamedWait(active, active, p); ok {
		t.Fatal("same observation registered")
	}
	restamped := active
	restamped.ObservedAt = active2.ObservedAt
	if _, ok := qualifyActiveNamedWait(active, restamped, p); ok {
		t.Fatal("restamped native evidence registered")
	}
	if _, ok := qualifySuccessfulNamedWait(active, active2, p, proof.identity); ok {
		t.Fatal("active evidence settled")
	}
	done, _ := namedWaitProofFixture(true, 0)
	done2, _ := namedWaitProofFixture(true, time.Second)
	if _, ok := qualifyActiveNamedWait(done, done2, p); ok {
		t.Fatal("terminal evidence registered")
	}
	if _, ok := qualifySuccessfulNamedWait(done, done2, p, proof.identity); !ok {
		t.Fatal("exact terminal evidence refused")
	}
	if _, ok := qualifySuccessfulNamedWait(done, done2, p, namedWaitIdentity{job: 71, check: 1070, suite: 40}); ok {
		t.Fatal("different persisted identity settled")
	}
	running, _ := namedWaitProofFixture(true, 0)
	running2, _ := namedWaitProofFixture(true, time.Second)
	for _, o := range []*CIObservation{&running, &running2} {
		o.Actions.Runs[0].Status, o.Actions.Runs[0].Conclusion = "in_progress", ""
		o.Attempts[0].Status, o.Attempts[0].Conclusion = "in_progress", ""
	}
	if _, ok := qualifySuccessfulNamedWait(running, running2, p, proof.identity); !ok {
		t.Fatal("exact named success in ongoing workflow refused")
	}
	for label, mutate := range map[string]func(*CIObservation){
		"incomplete gate authority": func(o *CIObservation) { o.Authority.State = "unproven" },
		"another app":               func(o *CIObservation) { o.Results.Checks[0].AppID++ },
		"another suite":             func(o *CIObservation) { o.Results.Checks[0].SuiteID++ },
		"check failure":             func(o *CIObservation) { o.Results.Checks[0].Conclusion = "failure" },
		"wrong context":             func(o *CIObservation) { o.Results.Checks[0].Name = "different" },
		"wrong check ID":            func(o *CIObservation) { o.Results.Checks[0].ID++ },
		"wrong merge":               func(o *CIObservation) { o.Candidate.MergeSHA = p.target.HeadSHA },
		"merge-keyed check":         func(o *CIObservation) { o.Results.Checks[0].HeadSHA = p.merge },
		"merge-keyed runs":          func(o *CIObservation) { o.Actions.HeadSHA = p.merge },
		"unverified merge":          func(o *CIObservation) { o.Candidate.MergeState = "pending" },
		"duplicate name": func(o *CIObservation) {
			j := o.Attempts[0].Jobs[0]
			j.ID++
			j.CheckRunID++
			o.Attempts[0].Jobs = append(o.Attempts[0].Jobs, j)
		},
		"newer native run": func(o *CIObservation) {
			r := o.Actions.Runs[0]
			r.ID++
			r.CheckSuiteID++
			r.RunNumber++
			o.Actions.Runs = append(o.Actions.Runs, r)
		},
		"moved attempt": func(o *CIObservation) { o.Actions.Runs[0].RunAttempt++ },
		"cancelled workflow": func(o *CIObservation) {
			o.Actions.Runs[0].Conclusion = "cancelled"
			o.Attempts[0].Conclusion = "cancelled"
		},
	} {
		t.Run(label, func(t *testing.T) {
			bad, _ := namedWaitProofFixture(true, 0)
			bad2, _ := namedWaitProofFixture(true, time.Second)
			mutate(&bad)
			mutate(&bad2)
			if _, ok := qualifySuccessfulNamedWait(bad, bad2, p, proof.identity); ok {
				t.Fatal("mismatched evidence settled")
			}
			if _, ok := qualifySuccessfulNamedWait(done, bad2, p, proof.identity); ok {
				t.Fatal("movement accepted")
			}
		})
	}
}

func TestNamedWaitProofIgnoresNewerPushAndAllowsNamedSuccessInFailedWorkflow(t *testing.T) {
	for _, finished := range []bool{false, true} {
		first, p := namedWaitProofFixture(finished, 0)
		last, _ := namedWaitProofFixture(finished, time.Second)
		for _, o := range []*CIObservation{&first, &last} {
			if finished {
				o.Actions.Runs[0].Conclusion = "failure"
				o.Attempts[0].Conclusion = "failure"
			}
			push := o.Actions.Runs[0]
			push.Event = "push"
			push.ID++
			push.CheckSuiteID++
			push.RunNumber++
			o.Actions.Runs = append(o.Actions.Runs, push)
			gate, err := LatestActionsRuns(*o.Actions)
			if err != nil || len(gate.Runs) != 1 || gate.Runs[0].Event != "push" {
				t.Fatalf("ordinary CI gate selection changed: %#v %v", gate, err)
			}
		}
		if !finished {
			if _, ok := qualifyActiveNamedWait(first, last, p); !ok {
				t.Fatal("newer push hid the active pull request run")
			}
			continue
		}
		if _, ok := qualifySuccessfulNamedWait(first, last, p, namedWaitIdentity{job: 70, check: 1070, suite: 40}); !ok {
			t.Fatal("newer push or failed sibling hid exact named-job success")
		}
	}
}
