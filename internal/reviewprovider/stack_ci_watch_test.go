package reviewprovider

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"testing"
)

const stackTestBaseRef = "stack/parent"

func newScopedStackCIFixture(t *testing.T, mode string) (*GitHub, CITarget) {
	t.Helper()
	repository := map[string]any{"id": scopedStackCIRepositoryID, "full_name": scopedStackCIRepository, "default_branch": "main"}
	prefix := "/repos/" + scopedStackCIRepository
	runs := prefix + "/actions/runs"
	headCommit := prefix + "/commits/" + candidateHead
	mergeCommit := prefix + "/commits/" + candidateMerge
	marker := scopedStackCIMarkerPrefix + "7 " + candidateMerge + " " + stackTestBaseRef
	conclusion := "success"
	if mode == "failure" || mode == "neutral" {
		conclusion = mode
	}
	var mu sync.Mutex
	calls := map[string]int{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		if r.Method != http.MethodGet {
			t.Error("unexpected provider method", r.Method)
		}
		key := r.URL.Path
		if r.URL.Query().Get("check_suite_id") != "" {
			key += "?suite"
		}
		calls[key]++
		call := calls[key]
		run := actionsRunFixture()
		run["workflow_id"], run["repository"] = scopedStackCIWorkflowID, repository
		if conclusion == "failure" {
			run["conclusion"] = "failure"
		}
		var body any
		switch r.URL.Path {
		case prefix + "/branches/main/protection":
			context := "validate"
			if mode == "changed_authority" && call > 1 {
				context = "another-check"
			}
			checks := []map[string]any{{"context": context, "app_id": scopedStackCIAppID}}
			if mode == "unrestricted_validate" {
				checks = append(checks, map[string]any{"context": context, "app_id": -1})
			}
			body = map[string]any{"required_status_checks": map[string]any{"strict": false, "contexts": []string{}, "checks": checks}}
		case prefix + "/rules/branches/main":
			body = []any{}
		case prefix + "/pulls/7":
			pull := candidatePullFixture()
			pull["base"] = map[string]any{"sha": candidateBase, "ref": stackTestBaseRef, "repo": repository}
			pull["head"] = map[string]any{"sha": candidateHead, "repo": repository}
			if mode == "changed_base" && call > 2 {
				pull["base"].(map[string]any)["ref"] = "stack/another"
			}
			body = pull
		case prefix + "/branches/" + stackTestBaseRef, prefix + "/branches/stack/another":
			branch := candidateBranchFixture()
			branch["name"] = strings.TrimPrefix(r.URL.Path, prefix+"/branches/")
			body = branch
		case prefix + "/git/commits/" + candidateMerge:
			body = candidateCommitFixture(candidateBase, candidateHead)
		case mergeCommit + "/check-suites":
			body = actionsEnvelope("check_suites", []map[string]any{}, 0)
			if mode == "changed_merge_results" && call > 2 {
				body = actionsEnvelope("check_suites", []map[string]any{{"id": 41, "head_sha": candidateMerge, "app": map[string]any{"id": scopedStackCIAppID}}}, 1)
			}
		case headCommit + "/check-suites":
			body = actionsEnvelope("check_suites", []map[string]any{{"id": 40, "head_sha": candidateHead, "app": map[string]any{"id": scopedStackCIAppID}}}, 1)
		case mergeCommit + "/check-runs":
			body = ciEnvelope([]map[string]any{}, 0)
			if mode == "changed_merge_results" && call > 1 {
				check := ciCheckFixture(2070)
				check["head_sha"], check["name"], check["conclusion"] = candidateMerge, "validate", "success"
				check["app"], check["check_suite"] = map[string]any{"id": scopedStackCIAppID}, map[string]any{"id": 41}
				body = ciEnvelope([]map[string]any{check}, 1)
			}
		case headCommit + "/check-runs":
			check := ciCheckFixture(1070)
			check["head_sha"], check["name"], check["conclusion"] = candidateHead, ScopedStackCIContext, conclusion
			check["app"], check["check_suite"] = map[string]any{"id": scopedStackCIAppID}, map[string]any{"id": 40}
			if mode == "foreign_app" || mode == "changed_check" && call > 1 {
				check["app"] = map[string]any{"id": scopedStackCIAppID + 1}
			}
			body = ciEnvelope([]map[string]any{check}, 1)
		case headCommit + "/statuses", mergeCommit + "/statuses":
			body = []any{}
		case runs:
			if mode == "changed_latest" && key == runs && call > 1 {
				run["run_attempt"] = 3
			}
			rows := []map[string]any{run}
			if mode == "older_cancelled_duplicate" || mode == "newer_cancelled_owner" {
				duplicate := actionsRunFixture()
				duplicate["workflow_id"], duplicate["repository"] = scopedStackCIWorkflowID, repository
				duplicate["id"], duplicate["check_suite_id"], duplicate["run_number"], duplicate["conclusion"] = 51, 41, 6, "cancelled"
				if mode == "newer_cancelled_owner" {
					duplicate["run_number"] = 8
				}
				rows = append(rows, duplicate)
			}
			if suite := r.URL.Query().Get("check_suite_id"); len(rows) == 2 && suite != "" {
				if suite == "41" {
					rows = rows[1:]
				} else {
					rows = rows[:1]
				}
			}
			body = actionsEnvelope("workflow_runs", rows, len(rows))
		case runs + "/50":
			if mode == "changed_attempt" && call > 1 {
				run["run_attempt"] = 3
			}
			body = run
		case runs + "/50/attempts/2/jobs":
			job := actionsJobFixture(70)
			job["head_sha"], job["name"], job["conclusion"] = candidateHead, ScopedStackCIContext, conclusion
			job["check_run_url"] = githubAPIURL + prefix + "/check-runs/1070"
			name := marker
			if mode == "wrong_merge" {
				name = strings.Replace(name, candidateMerge, strings.Repeat("d", 40), 1)
			}
			step := map[string]any{"name": name, "status": "completed", "conclusion": "success"}
			steps := []map[string]any{step}
			if mode == "duplicate_marker" {
				steps = append(steps, step)
			}
			job["steps"] = steps
			if mode == "malformed_steps" {
				job["steps"] = "unusable step inventory"
			}
			body = actionsEnvelope("jobs", []map[string]any{job}, 1)
		default:
			t.Error("unexpected provider path", r.URL.Path)
			http.NotFound(w, r)
			return
		}
		_ = json.NewEncoder(w).Encode(body)
	}))
	t.Cleanup(server.Close)
	target := CITarget{Repository: scopedStackCIRepository, RepositoryID: scopedStackCIRepositoryID, PullNumber: 7, HeadSHA: candidateHead, BaseSHA: candidateBase, BaseRef: stackTestBaseRef}
	return testGitHub(server, "synthetic-stack-ci-token"), target
}

func TestObserveScopedStackCIRequiresExactTerminalEvidence(t *testing.T) {
	for _, mode := range []string{"success", "failure", "older_cancelled_duplicate", "newer_cancelled_owner", "neutral", "wrong_merge", "duplicate_marker", "malformed_steps", "foreign_app", "changed_attempt", "changed_base", "changed_authority", "changed_check", "changed_latest", "changed_merge_results"} {
		t.Run(mode, func(t *testing.T) {
			g, target := newScopedStackCIFixture(t, mode)
			original, err := g.ObserveCIGate(t.Context(), target, "main")
			if err != nil || !scopedStackDefaultCheckMissing(original) || original.Selection != "head" {
				t.Fatalf("ordinary gate did not retain a missing protected check: %#v %v", original, err)
			}
			wantAuthority := original.Authority
			wantAuthority.Checks = append([]RequiredCheck(nil), original.Authority.Checks...)
			got, err := g.ObserveScopedStackCI(t.Context(), original)
			if err != nil {
				t.Fatal(err)
			}
			wantConclusion := mode
			if mode == "older_cancelled_duplicate" {
				wantConclusion = "success"
			}
			if wantConclusion == "success" || wantConclusion == "failure" {
				if got == nil || got.MergeSHA != candidateMerge || got.RunID != 50 || got.RunAttempt != 2 || got.Check.ID != 1070 || got.Check.Conclusion != wantConclusion || got.ObservedAt.Before(original.ObservedAt) {
					t.Fatalf("wrong exact stack verdict: %#v", got)
				}
			} else if got != nil {
				t.Fatalf("credited unsupported stack evidence: %#v", got)
			}
			if !reflect.DeepEqual(original.Authority, wantAuthority) {
				t.Fatal("stack observation modified protected authority")
			}
		})
	}
}

// Only the exact App-bound default validate check is substituted. An
// unrestricted same-context requirement must remain in Others, still unproven.
func TestScopedStackCIRetainsUnrestrictedValidateRequirement(t *testing.T) {
	g, target := newScopedStackCIFixture(t, "unrestricted_validate")
	original, err := g.ObserveCIGate(t.Context(), target, "main")
	if err != nil || original.State != "unproven" || len(original.Assessment.Checks) != 2 {
		t.Fatalf("fixture did not retain both exact authorities: %+v %v", original.Assessment, err)
	}
	got, err := g.ObserveScopedStackCI(t.Context(), original)
	if err != nil || got == nil || len(got.Others) != 1 || got.Others[0].Context != "validate" || got.Others[0].AppID != 0 || got.Others[0].State != "unproven" {
		t.Fatalf("scoped proof swallowed independent unrestricted validate: %+v %v", got, err)
	}
	// A duplicate exact assessment must not stand in for the independent
	// unrestricted requirement, even when counts happen to agree.
	for _, entry := range original.Assessment.Checks {
		if entry.AppID == scopedStackCIAppID {
			original.Assessment.Checks = []RequiredCIAssessmentCheck{entry, entry}
			break
		}
	}
	var unused *GitHub
	if got, err := unused.ObserveScopedStackCI(t.Context(), original); got != nil || err != nil {
		t.Fatalf("duplicate assessment bypassed exact coverage: %+v %v", got, err)
	}
}

func TestObserveScopedStackCIRefusesOtherAuthoritiesBeforeReading(t *testing.T) {
	for _, mutate := range []func(*CIObservation){
		func(o *CIObservation) { o.Target.RepositoryID++ },
		func(o *CIObservation) { o.Target.Repository = "another/firecontroller" },
		func(o *CIObservation) { o.Target.BaseRef = "main" },
		func(o *CIObservation) { o.Target.BaseRef = "develop" },
		func(o *CIObservation) { o.Authority.Branch = "develop" },
		func(o *CIObservation) { o.Authority.Checks[0].AppID = 0 },
		func(o *CIObservation) {
			o.Authority.Checks = append(o.Authority.Checks, RequiredCheck{Context: "other"})
		},
		func(o *CIObservation) { o.Authority.Checks[0].Context = "other" },
		func(o *CIObservation) { o.Candidate.MergeBaseParentSHA = strings.Repeat("e", 40) },
		func(o *CIObservation) { o.Assessment.Checks[0].Reason = "ci_check_origin_unproven" },
		func(o *CIObservation) { o.Assessment.Checks[0].StatusID = 300 },
		func(o *CIObservation) { o.TestMergeResults = nil },
		func(o *CIObservation) { o.TestMergeResults.HeadSHA = candidateHead },
		func(o *CIObservation) { o.TestMergeResults.Repository = "another/firecontroller" },
		func(o *CIObservation) { o.TestMergeResults.Checks = []CICheckRun{{Name: "validate"}} },
		func(o *CIObservation) { o.TestMergeResults.Statuses = []CICommitStatus{{Context: "validate"}} },
	} {
		g, target := newScopedStackCIFixture(t, "success")
		original, err := g.ObserveCIGate(t.Context(), target, "main")
		if err != nil {
			t.Fatal(err)
		}
		mutate(&original)
		var unused *GitHub
		if got, err := unused.ObserveScopedStackCI(t.Context(), original); got != nil || err != nil {
			t.Fatalf("invalid request caused a provider read: %#v %v", got, err)
		}
	}
}

func TestScopedStackCIMarkerRejectsMalformedOrAmbiguousSteps(t *testing.T) {
	prefix := scopedStackCIMarkerPrefix + strconv.Itoa(7) + " " + candidateMerge + " "
	step := func(name, conclusion string) map[string]any {
		return map[string]any{"name": name, "status": "completed", "conclusion": conclusion}
	}
	marker := prefix + stackTestBaseRef
	for _, test := range []struct {
		steps any
		want  string
	}{
		{[]any{step("Set up job", "success"), step(marker, "success")}, marker},
		{[]any{step(marker, "skipped")}, ""},
		{[]any{step(prefix+" "+stackTestBaseRef, "success")}, ""},
		{[]any{step(marker, "success"), step("Stack comparison v0", "failure")}, ""},
		{map[string]any{"wrong": "shape"}, ""},
	} {
		raw, err := json.Marshal(test.steps)
		if err != nil {
			t.Fatal(err)
		}
		if got := scopedStackCIMarker(raw); got != test.want {
			t.Fatalf("wrong proof from %s: %q", raw, got)
		}
	}
}
