package reviewexec

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/FireController-FireDevOps/FireController/internal/reviewprovider"
)

type pullMergeFixture struct {
	target  reviewprovider.PullMergeTarget
	reads   int
	actions []string
	refusal *reviewprovider.Error
	// afterRefusal is GitHub's merge state once it has refused; UNSTABLE if empty.
	afterRefusal string
	// required holds the checks GitHub requires on any base branch.
	required []reviewprovider.RequiredCheck
}

func (f *pullMergeFixture) RequiredCheckAuthority(_ context.Context, repository, branch string) (reviewprovider.RequiredCheckAuthority, error) {
	return reviewprovider.RequiredCheckAuthority{State: "complete", Repository: repository, Branch: branch, Checks: f.required}, nil
}

func (f *pullMergeFixture) ReadPullMergeTarget(_ context.Context, _ string, _, _ int64) (reviewprovider.PullMergeTarget, error) {
	f.reads++
	return f.target, nil
}

func (f *pullMergeFixture) ChangePullMerge(_ context.Context, _ reviewprovider.PullMergeTarget, action, _ string) (reviewprovider.Pull, error) {
	f.actions = append(f.actions, action)
	if f.refusal != nil {
		err := f.refusal
		f.refusal = nil
		// Only non-required checks fail: GitHub calls this mergeable now.
		f.target.Pull.MergeStateStatus = "UNSTABLE"
		if f.afterRefusal != "" {
			f.target.Pull.MergeStateStatus = f.afterRefusal
		}
		return reviewprovider.Pull{}, err
	}
	pull := &f.target.Pull
	switch action {
	case "enable":
		pull.AutoMerge = &reviewprovider.AutoMerge{Method: "squash", EnabledBy: "fixture"}
	case "disable":
		pull.AutoMerge = nil
	case "merge":
		pull.State, pull.Merged, pull.MergedAt = "closed", true, "2026-12-13T09:00:00Z"
	}
	return *pull, nil
}

func TestPullMergeRouteRequiresWriteAndClosedReviews(t *testing.T) {
	f := queueEnrollmentFixture(t)
	configureQueue(t, f, 0, 2, 4, 6)
	pull := publishQueueTopology(t, f)[4] // The base is another PR's branch.
	pull.Mergeability, pull.MergeStateStatus = "mergeable", "BLOCKED"
	provider := &pullMergeFixture{target: reviewprovider.PullMergeTarget{
		Pull: pull, Repository: reviewprovider.Repository{ID: 801, FullName: "owner/repo", DefaultBranch: "main"},
	}}
	f.e.SetPullMergeProvider("test-capability", provider)

	path := "/api/v1/projects/" + attemptProject + "/reviews/pulls/4/merge"
	post := func(token, action, key, code string, status int) {
		t.Helper()
		body := encoded(pullMergeRequest{Action: action, HeadSHA: pull.HeadSHA, BaseRef: pull.BaseRef})
		res := f.request(http.MethodPost, path, token, key, body)
		if res.Code != status || !strings.Contains(res.Body.String(), code) {
			t.Fatalf("%s: HTTP %d %s", key, res.Code, res.Body.String())
		}
	}
	post(f.reader, "enable", "reader", "forbidden", 403)
	post(f.writer, "enable", "reviews-open", "github_merge_reviews_open", 409)
	if provider.reads != 0 {
		t.Fatal("refused action reached GitHub")
	}
	for _, name := range []string{"cli", "hosted"} {
		rev := int64(1)
		if _, err := f.e.ConfigureRoundControl(t.Context(), f.scope(t, attemptProject, f.writer, false), "close-"+name, 4, name, RoundControlRequest{ExpectedRevision: &rev, Action: "close"}); err != nil {
			t.Fatal(err)
		}
	}

	provider.target.Pull.HeadSHA = strings.Repeat("f", 40)
	post(f.writer, "enable", "stale-head", "github_merge_changed", 409)
	if len(provider.actions) != 0 {
		t.Fatal("stale head triggered a GitHub write")
	}
}

// Auto-merge can always be turned off, even when open reviews keep it from
// being turned on.
func TestPullMergeTurnsAutoMergeOffWhileReviewsAreOpen(t *testing.T) {
	f := queueEnrollmentFixture(t)
	configureQueue(t, f, 0, 2, 4, 6)
	pull := publishQueueTopology(t, f)[4]
	pull.Mergeability, pull.MergeStateStatus = "mergeable", "BLOCKED"
	pull.AutoMerge = &reviewprovider.AutoMerge{Method: "squash", EnabledBy: "fixture"}
	provider := &pullMergeFixture{target: reviewprovider.PullMergeTarget{
		Pull: pull, Repository: reviewprovider.Repository{ID: 801, FullName: "owner/repo", DefaultBranch: "main"},
	}}
	f.e.SetPullMergeProvider("test-capability", provider)
	post := func(action, code string, status int) {
		t.Helper()
		res := f.request(http.MethodPost, "/api/v1/projects/"+attemptProject+"/reviews/pulls/4/merge", f.writer, action+"-open", encoded(pullMergeRequest{Action: action, HeadSHA: pull.HeadSHA, BaseRef: pull.BaseRef}))
		if res.Code != status || !strings.Contains(res.Body.String(), code) {
			t.Fatalf("%s: HTTP %d %s", action, res.Code, res.Body.String())
		}
	}
	post("disable", "disarmed", 200)
	post("enable", "github_merge_reviews_open", 409)
	post("merge", "github_merge_reviews_open", 409)
	if !slices.Equal(provider.actions, []string{"disable"}) {
		t.Fatalf("unexpected provider writes: %v", provider.actions)
	}
}

// Auto-merge can be turned on before reviews finish only where GitHub waits for
// the merge gate, and doing so never merges the PR.
func TestPullMergeTurnsAutoMergeOnWhileReviewsAreOpen(t *testing.T) {
	f := queueEnrollmentFixture(t)
	configureQueue(t, f, 0, 2, 4, 6)
	pull := publishQueueTopology(t, f)[4]
	pull.Mergeability, pull.MergeStateStatus = "mergeable", "BLOCKED"
	provider := &pullMergeFixture{target: reviewprovider.PullMergeTarget{
		Pull: pull, Repository: reviewprovider.Repository{ID: 801, FullName: "owner/repo", DefaultBranch: "main"},
	}, required: []reviewprovider.RequiredCheck{{Context: "build"}}}
	f.e.SetPullMergeProvider("test-capability", provider)
	post := func(action, key, code string, status int) {
		t.Helper()
		res := f.request(http.MethodPost, "/api/v1/projects/"+attemptProject+"/reviews/pulls/4/merge", f.writer, key, encoded(pullMergeRequest{Action: action, HeadSHA: pull.HeadSHA, BaseRef: pull.BaseRef}))
		if res.Code != status || !strings.Contains(res.Body.String(), code) {
			t.Fatalf("%s: HTTP %d %s", key, res.Code, res.Body.String())
		}
	}
	post("enable", "not-required", "set to require FireController’s review check", 409)
	if provider.reads != 0 || len(provider.actions) != 0 {
		t.Fatal("early auto-merge reached GitHub without a required gate", provider.reads, provider.actions)
	}
	provider.required = append(provider.required, reviewprovider.RequiredCheck{Context: reviewprovider.MergeGateContext})
	post("enable", "early", "armed", 200)
	post("disable", "off", "disarmed", 200)
	post("merge", "merge", "github_merge_reviews_open", 409)
	draft := true
	provider.target.Pull.IsDraft = &draft
	post("enable", "draft", "github_merge_draft", 409)
	draft = false
	// GitHub says the PR is mergeable now: with reviews open that must not merge it.
	provider.refusal = &reviewprovider.Error{Code: "github_merge_clean"}
	post("enable", "clean", "github_merge_reviews_open", 409)
	if !slices.Equal(provider.actions, []string{"enable", "disable", "enable"}) {
		t.Fatalf("unexpected provider writes: %v", provider.actions)
	}
}

func TestCIReviewCheckHoldsOnlyWhenEveryOtherRequiredCheckPassed(t *testing.T) {
	const gate = reviewprovider.MergeGateContext
	observe := func(states ...string) reviewprovider.CIObservation {
		var o reviewprovider.CIObservation
		o.Authority = reviewprovider.RequiredCheckAuthority{State: "complete", Branch: "main"}
		for i := 0; i < len(states); i += 2 {
			o.Authority.Checks = append(o.Authority.Checks, reviewprovider.RequiredCheck{Context: states[i]})
			o.Assessment.Checks = append(o.Assessment.Checks, reviewprovider.RequiredCIAssessmentCheck{Context: states[i], State: states[i+1]})
		}
		return o
	}
	unjudged := observe("build", "satisfied", gate, "failed")
	unjudged.Assessment.Checks = unjudged.Assessment.Checks[1:]
	for name, test := range map[string]struct {
		observation reviewprovider.CIObservation
		base, want  string
	}{
		"only reviews hold": {observe("build", "satisfied", gate, "failed"), "main", "holding"},
		"build pending":     {observe("build", "pending", gate, "pending"), "main", "required"},
		"build unjudged":    {unjudged, "main", "required"},
		"gate not required": {observe("build", "satisfied"), "main", ""},
		"another base":      {observe("build", "satisfied", gate, "failed"), "feature/one", ""},
	} {
		if got := ciReviewCheck(test.observation, test.base); got != test.want {
			t.Errorf("%s: got %q, want %q", name, got, test.want)
		}
	}
}

func TestCIReviewCheckDoesNotHideOverlappingReruns(t *testing.T) {
	const gate = reviewprovider.MergeGateContext
	current := reviewprovider.ActionsHeadRun{ID: 80, WorkflowID: 100, RunNumber: 12, RunAttempt: 1, Event: "pull_request", Status: "completed", Conclusion: "success"}
	older := current
	older.ID, older.RunNumber, older.RunAttempt = 70, 11, 2
	for _, tc := range []struct{ gate, status, conclusion, want string }{
		{"failed", "queued", "", "required"},
		{"pending", "completed", "failure", "required"},
		{"failed", "completed", "success", "holding"},
	} {
		t.Run(tc.gate+"_"+tc.status+"_"+tc.conclusion, func(t *testing.T) {
			retry := older
			retry.Status, retry.Conclusion = tc.status, tc.conclusion
			o := reviewprovider.CIObservation{
				Authority: reviewprovider.RequiredCheckAuthority{State: "complete", Branch: "main", Checks: []reviewprovider.RequiredCheck{{Context: "build"}, {Context: gate}}},
				Assessment: reviewprovider.RequiredCIAssessment{State: tc.gate, Checks: []reviewprovider.RequiredCIAssessmentCheck{
					{Context: "build", State: "satisfied", CheckRunID: 300, RunID: 80},
					{Context: gate, State: tc.gate},
				}},
				Actions: &reviewprovider.ActionsHeadInventory{Runs: []reviewprovider.ActionsHeadRun{retry, current}},
			}
			if got := ciReviewCheck(o, "main"); got != tc.want {
				t.Fatalf("got %q, want %q", got, tc.want)
			}
			if o.Assessment.State != tc.gate || o.Assessment.Checks[0].State != "satisfied" {
				t.Fatal("display rewrote the assessment")
			}
			o.Actions.Runs[0].WorkflowID++
			if got := ciReviewCheck(o, "main"); got != "holding" {
				t.Fatalf("unrelated workflow affected display: %q", got)
			}
		})
	}
}

func TestPullMergeReviewClosedNeedsReadableIncomingCount(t *testing.T) {
	item := RoundProgressItem{Channels: []RoundProgressChannel{{Channel: "cli", Configured: true, Closed: true}}}
	for _, test := range []struct {
		incoming *int64
		want     bool
	}{{nil, false}, {new(int64(1)), false}, {new(int64(0)), true}} {
		item.IncomingRoutesPending = test.incoming
		if got := pullMergeReviewClosed(item, []string{"cli"}); got != test.want {
			t.Fatalf("incoming %v: closed=%v, want %v", test.incoming, got, test.want)
		}
	}
}

func TestPullMergePersistsSourceAndFallsBackOnlyWhenClean(t *testing.T) {
	f := queueEnrollmentFixture(t)
	configureQueue(t, f, 0, 2, 4, 6)
	pull := publishQueueTopology(t, f)[4]
	pull.Mergeability, pull.MergeStateStatus = "mergeable", "BLOCKED"
	provider := &pullMergeFixture{target: reviewprovider.PullMergeTarget{
		Pull: pull, Repository: reviewprovider.Repository{ID: 801, FullName: "owner/repo", DefaultBranch: "main"},
	}}
	f.e.SetPullMergeProvider("test-capability", provider)
	for _, name := range []string{"cli", "hosted"} {
		rev := int64(1)
		if _, err := f.e.ConfigureRoundControl(t.Context(), f.scope(t, attemptProject, f.writer, false), "close-"+name, 4, name, RoundControlRequest{ExpectedRevision: &rev, Action: "close"}); err != nil {
			t.Fatal(err)
		}
	}
	path := "/api/v1/projects/" + attemptProject + "/reviews/pulls/4"
	login := httptest.NewRequest("POST", "http://localhost/api/v1/projects/"+attemptProject+"/browser-session", nil)
	login.SetPathValue("project_id", attemptProject)
	login.Header.Set("Authorization", "Bearer "+f.writer)
	login.Header.Set("X-FC-Instance", f.store.InstanceID())
	sessionID := strings.Repeat("a", 32)
	session, cookie, err := f.store.CreateBrowserSession(login, sessionID)
	if err != nil || !session.AllowWrites {
		t.Fatalf("could not create writer browser session: %v", err)
	}
	browserAction := func(intent, key, origin string) *httptest.ResponseRecorder {
		body := encoded(pullMergeRequest{Action: intent, HeadSHA: pull.HeadSHA, BaseRef: pull.BaseRef})
		request := httptest.NewRequest("POST", "http://localhost"+path+"/merge", strings.NewReader(body))
		request.Header.Set("Origin", origin)
		request.Header.Set("X-FC-Browser-Session", sessionID)
		request.Header.Set("X-FC-Instance", f.store.InstanceID())
		request.Header.Set("Idempotency-Key", key)
		request.AddCookie(cookie)
		response := httptest.NewRecorder()
		f.handler.ServeHTTP(response, request)
		return response
	}
	action := func(intent, key, want string, status int) {
		t.Helper()
		res := browserAction(intent, key, "http://localhost")
		if res.Code != status || !strings.Contains(res.Body.String(), want) {
			t.Fatalf("%s: HTTP %d %s", key, res.Code, res.Body.String())
		}
	}

	evidenceHTTPRequire(t, browserAction("enable", "other-origin", "https://other.example"), 403, "forbidden")
	// A deploy waiting for running reviews must not lock anyone out of merging.
	f.e.deploymentDrain("begin")
	action("enable", "enable", "armed", 200)
	if got := f.e.deploymentDrain("cancel"); got.ActiveDispatches != 0 {
		t.Fatal("a finished merge still holds the drain", got)
	}
	action("enable", "enable", "armed", 200)
	action("disable", "disable", "disarmed", 200)
	draft := true
	provider.target.Pull.IsDraft = &draft
	action("enable", "draft", "github_merge_draft", 409)
	draft = false
	action("enable", "enable", "github_merge_unconfirmed", 409)
	provider.refusal = &reviewprovider.Error{Code: "provider_unauthorized"}
	action("enable", "forbidden", "github_merge_permission", 403)
	refused := f.request(http.MethodGet, path+"?include_merge_status=true", f.reader, "", "")
	evidenceHTTPRequire(t, refused, 200, "")
	if !strings.Contains(refused.Body.String(), `"unavailable_action":"enable"`) {
		t.Fatal("confirmed refusal unavailable to the browser", refused.Body.String())
	}
	provider.refusal = &reviewprovider.Error{Code: "github_merge_refused", Message: "GitHub refused the merge action: Auto merge is not allowed for this repository"}
	action("enable", "refused", "Auto merge is not allowed for this repository", 409)
	provider.target.Pull.MergeStateStatus = "BLOCKED"
	provider.refusal = &reviewprovider.Error{Code: "github_merge_clean"}
	action("enable", "clean-race", "merged", 200)
	if !slices.Equal(provider.actions, []string{"enable", "disable", "enable", "enable", "enable", "merge"}) {
		t.Fatalf("unexpected provider writes: %v", provider.actions)
	}
	result := f.request(http.MethodGet, path+"?include_merge_status=true", f.reader, "", "")
	if result.Code != 200 || !strings.Contains(result.Body.String(), `"state":"merged"`) ||
		strings.Contains(result.Body.String(), "unavailable_action") {
		t.Fatalf("retained source was not refreshed: %d %s", result.Code, result.Body.String())
	}
}

// GitHub can regenerate a PR's test merge between FireController's read and
// the merge mutation, so the required review gate status is briefly missing.
// The refusal must not leave the queue showing the stale "Merge: Ready".
func TestPullMergeRefusalRefreshesStaleReadyState(t *testing.T) {
	f := queueEnrollmentFixture(t)
	configureQueue(t, f, 0, 2, 4, 6)
	pull := publishQueueTopology(t, f)[4]
	pull.Mergeability, pull.MergeStateStatus = "mergeable", "UNSTABLE"
	provider := &pullMergeFixture{target: reviewprovider.PullMergeTarget{
		Pull: pull, Repository: reviewprovider.Repository{ID: 801, FullName: "owner/repo", DefaultBranch: "main"},
	}, afterRefusal: "BLOCKED"}
	f.e.SetPullMergeProvider("test-capability", provider)
	for _, name := range []string{"cli", "hosted"} {
		rev := int64(1)
		if _, err := f.e.ConfigureRoundControl(t.Context(), f.scope(t, attemptProject, f.writer, false), "close-"+name, 4, name, RoundControlRequest{ExpectedRevision: &rev, Action: "close"}); err != nil {
			t.Fatal(err)
		}
	}
	provider.refusal = &reviewprovider.Error{Code: "github_merge_refused",
		Message: `GitHub refused the merge action: Required status check "FireController review gate" is expected.`}
	path := "/api/v1/projects/" + attemptProject + "/reviews/pulls/4"
	res := f.request(http.MethodPost, path+"/merge", f.writer, "gate-race", encoded(pullMergeRequest{Action: "merge", HeadSHA: pull.HeadSHA, BaseRef: pull.BaseRef}))
	if res.Code != 409 || !strings.Contains(res.Body.String(), "review gate has not republished") {
		t.Fatalf("refusal: HTTP %d %s", res.Code, res.Body.String())
	}
	if provider.reads != 2 {
		t.Fatalf("GitHub state was not re-read after the refusal: %d reads", provider.reads)
	}
	result := f.request(http.MethodGet, path+"?include_merge_status=true", f.reader, "", "")
	if result.Code != 200 || !strings.Contains(result.Body.String(), `"reason":"github_blocked"`) {
		t.Fatalf("queue kept the stale merge state: %d %s", result.Code, result.Body.String())
	}
}
