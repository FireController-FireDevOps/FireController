package client_test

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/FireController-FireDevOps/FireController/internal/client"
)

func TestAgentCIWatchExplainsControllerAndGitHubPendingWithoutChangingFacts(t *testing.T) {
	for _, test := range []struct {
		name, reason, observed, phase, explanation string
		required, satisfied, pending, unproven     int64
	}{
		{"not observed", "ci_watch_check_pending", "", "not_observed", "mean unknown", 0, 0, 0, 0},
		{"refresh zero", "ci_watch_refresh_pending", "", "refreshing", "newer controller check", 0, 0, 0, 0},
		{"refresh earlier green", "ci_watch_refresh_pending", "2026-11-01T00:00:00Z", "refreshing", "earlier counts and checks are informational", 1, 1, 0, 0},
		{"GitHub pending", "ci_required_checks_pending", "2026-11-01T00:00:00Z", "checks_pending", "GitHub checks still pending as of observed_at", 1, 0, 1, 0},
		{"mixed pending and missing evidence", "ci_required_checks_pending", "2026-11-01T00:00:00Z", "checks_unproven", "missing required-check evidence", 2, 0, 1, 1},
		{"missing evidence", "ci_required_checks_unproven", "2026-11-01T00:00:00Z", "checks_unproven", "missing required-check evidence", 1, 0, 0, 1},
		{"unavailable", "ci_watch_source_unavailable", "", "observation_unproven", "not established a current required-CI result", 0, 0, 0, 0},
		{"coherence changed pending", "ci_observation_changed", "2026-11-01T00:00:00Z", "observation_unproven", "collected counts remain informational", 1, 0, 1, 0},
		{"coherence changed unproven", "ci_observation_changed", "2026-11-01T00:00:00Z", "observation_unproven", "collected counts remain informational", 1, 0, 0, 1},
		{"coherence changed", "ci_observation_changed", "2026-11-01T00:00:00Z", "observation_unproven", "collected counts remain informational", 1, 1, 0, 0},
	} {
		t.Run(test.name, func(t *testing.T) {
			item := client.CIWatchTargetResult{PullNumber: 2, HeadSHA: strings.Repeat("a", 40), BaseSHA: strings.Repeat("b", 40), State: "pending", Reason: test.reason, ObservedAt: test.observed, Required: test.required, Satisfied: test.satisfied, Pending: test.pending, Unproven: test.unproven, Checks: []client.ReviewCIContext{}}
			if test.required > 0 {
				state := "satisfied"
				if test.pending > 0 {
					state = "pending"
				}
				if test.unproven > 0 {
					state = "unproven"
				}
				item.Checks = []client.ReviewCIContext{{Context: "Required build", State: state, Reason: "original_reason"}}
			}
			original := client.CIWatchResult{ProjectID: "original_project", State: "pending", TimedOut: true, Targets: []client.CIWatchTargetResult{item}}
			before, _ := json.Marshal(original)
			out := client.AgentCIWatch(original)
			if !reflect.DeepEqual(out.CIWatchResult, original) || len(out.Targets) != 1 || !reflect.DeepEqual(out.Targets[0].CIWatchTargetResult, item) || out.Targets[0].Phase != test.phase || out.Targets[0].Diagnostic == nil || !strings.Contains(out.Targets[0].Diagnostic.Explanation, test.explanation) {
				t.Fatal("wrong controller/GitHub distinction or changed raw result", out)
			}
			if !strings.Contains(out.Targets[0].Diagnostic.NextAction, "another bounded CI wait") {
				t.Fatal("invented surviving watcher or missing supported followup", out)
			}
			encoded, _ := json.Marshal(out)
			var got, want map[string]any
			_ = json.Unmarshal(encoded, &got)
			_ = json.Unmarshal(before, &want)
			delete(got, "all_targets_passed")
			for _, v := range got["targets"].([]any) {
				target := v.(map[string]any)
				delete(target, "phase")
				delete(target, "diagnostic")
				if _, exists := target["next_check_at"]; exists {
					t.Fatal("invented schedule metadata")
				}
			}
			if !reflect.DeepEqual(got, want) {
				t.Fatal("projection changed original wire facts", string(encoded))
			}
			after, _ := json.Marshal(original)
			if string(before) != string(after) {
				t.Fatal("projection mutated input")
			}
		})
	}
	for _, state := range []string{"passed", "failed", "superseded", "unconfigured", "closed"} {
		out := client.AgentCIWatch(client.CIWatchResult{State: state, Targets: []client.CIWatchTargetResult{{State: state, Reason: "ci_watch_check_pending"}}})
		if out.Targets[0].Diagnostic != nil || out.Targets[0].Phase != "" {
			t.Fatal("terminal state reclassified as acquisition delay", out)
		}
	}
}

func TestAgentCIWatchPendingContinuationKeepsOnlyTrustedBase(t *testing.T) {
	head, base := strings.Repeat("a", 40), strings.Repeat("b", 40)
	for _, test := range []struct {
		name, originalBase, observedHead, observedBase, observedAt, want string
	}{
		{"explicit", base, head, "", "", "Keep the original base_sha"},
		{"observed", "", head, base, "2026-11-01T00:00:00Z", "returned observed_base_sha as base_sha"},
		{"no observation", "", head, base, "", "verify the original comparison"},
		{"different head", "", base, base, "2026-11-01T00:00:00Z", "verify the original comparison"},
		{"invalid observed base", "", head, "unproven", "2026-11-01T00:00:00Z", "verify the original comparison"},
	} {
		t.Run(test.name, func(t *testing.T) {
			item := client.CIWatchTargetResult{HeadSHA: head, BaseSHA: test.originalBase, ObservedHeadSHA: test.observedHead,
				ObservedBaseSHA: test.observedBase, ObservedAt: test.observedAt, State: "pending"}
			out := client.AgentCIWatch(client.CIWatchResult{State: "pending", Targets: []client.CIWatchTargetResult{item}})
			target := out.Targets[0]
			if out.AllTargetsPassed || !reflect.DeepEqual(target.CIWatchTargetResult, item) || target.Diagnostic == nil ||
				!strings.Contains(target.Diagnostic.NextAction, test.want) {
				t.Fatal("continuation changed the raw result or failed to retain the existing comparison", out)
			}
			t.Run("running main job", func(t *testing.T) {
				item.MainJob = &client.CIMainJobObservation{Status: "running"}
				out := client.AgentCIWatch(client.CIWatchResult{State: "pending", Targets: []client.CIWatchTargetResult{item}})
				target := out.Targets[0]
				if out.AllTargetsPassed || target.Phase != "running" ||
					!reflect.DeepEqual(target.CIWatchTargetResult, item) || target.Diagnostic == nil ||
					!strings.Contains(target.Diagnostic.Explanation, "required CI has not passed") ||
					!strings.Contains(target.Diagnostic.NextAction, "omit return_on_start") ||
					!strings.Contains(target.Diagnostic.NextAction, test.want) {
					t.Fatal("running wake changed the raw result, verdict or exact comparison guidance", out)
				}
			})
		})
	}
}

func TestAgentCIWatchSeparatesWakeStateFromAllTargetsPassed(t *testing.T) {
	for _, tc := range []struct {
		name, state string
		targets     []string
		all         bool
	}{
		{"one pass still pending", "passed", []string{"passed", "pending"}, false},
		{"all passed", "passed", []string{"passed", "passed"}, true},
		{"failure still pending", "failed", []string{"failed", "pending"}, false},
		{"superseded", "superseded", []string{"superseded", "pending"}, false},
		{"unconfigured", "unconfigured", []string{"unconfigured"}, false},
		{"pass and unconfigured", "passed", []string{"passed", "unconfigured"}, false},
		{"zero targets", "pending", []string{}, false},
		{"single passed", "passed", []string{"passed"}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			value := client.CIWatchResult{State: tc.state, Targets: []client.CIWatchTargetResult{}}
			for i, state := range tc.targets {
				value.Targets = append(value.Targets, client.CIWatchTargetResult{PullNumber: int64(i + 1), State: state, Checks: []client.ReviewCIContext{}})
			}
			before, _ := json.Marshal(value)
			out := client.AgentCIWatch(value)
			encoded, _ := json.Marshal(out)
			var fields map[string]json.RawMessage
			if json.Unmarshal(encoded, &fields) != nil {
				t.Fatal("invalid projection")
			}
			var all bool
			if fields["all_targets_passed"] == nil || json.Unmarshal(fields["all_targets_passed"], &all) != nil || all != tc.all || out.State != tc.state {
				t.Fatal("wake state implied whole batch success", string(encoded))
			}
			after, _ := json.Marshal(value)
			if string(after) != string(before) || !reflect.DeepEqual(out.CIWatchResult, value) {
				t.Fatal("batch indicator changed raw facts")
			}
		})
	}
}

func TestAgentCIWatchUsesUnchangedValidatedReadTransport(t *testing.T) {
	pins := ciWatchPins()[:1]
	raw := client.CIWatchResult{ProjectID: "project-one", State: "pending", TimedOut: true, Targets: []client.CIWatchTargetResult{{PullNumber: pins[0].PullNumber, HeadSHA: pins[0].HeadSHA, BaseSHA: pins[0].BaseSHA, State: "pending", Reason: "ci_merge_base_mismatch", Checks: []client.ReviewCIContext{}}}}
	var posts atomic.Int64
	service := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-FC-CI-Watch", "change-v3")
		if r.URL.Path == "/api/v1/instance" {
			handshake(w)
			return
		}
		posts.Add(1)
		body, err := io.ReadAll(r.Body)
		var input struct {
			Targets []client.CIWatchTarget `json:"targets"`
		}
		if err != nil || json.Unmarshal(body, &input) != nil || !reflect.DeepEqual(input.Targets, pins) || r.Method != "POST" || r.URL.Path != "/api/v1/projects/project-one/reviews/ci/watch" || r.Header.Get("Prefer") != "wait=60" || r.Header.Get("Idempotency-Key") != "" || r.Header.Get("X-FC-CI-Watch-Observation") != "" {
			t.Error("output helper changed transport or source pins")
		}
		write(w, 200, raw)
	}))
	defer service.Close()
	c := newClient(t, service)
	value, err := c.WatchCI(t.Context(), pins, 60)
	if err != nil || !reflect.DeepEqual(value, raw) {
		t.Fatal("strict typed read changed", value, err)
	}
	out := client.AgentCIWatch(value)
	if posts.Load() != 1 || out.Targets[0].Phase != "observation_unproven" || out.Targets[0].Diagnostic == nil || !strings.Contains(out.Targets[0].Diagnostic.NextAction, "reconcile the PR branch") {
		t.Fatal("output adaptation requested extra reads or failed", out, posts.Load())
	}
}

func TestAgentCIWatchReusesCanonicalMergeRefusalGuidance(t *testing.T) {
	for _, reason := range []string{"ci_merge_base_mismatch", "ci_merge_identity_unproven", "ci_merge_pending"} {
		t.Run(reason, func(t *testing.T) {
			item := client.CIWatchTargetResult{PullNumber: 2, HeadSHA: strings.Repeat("a", 40), BaseSHA: strings.Repeat("b", 40), ObservedHeadSHA: strings.Repeat("a", 40), ObservedBaseSHA: strings.Repeat("c", 40), State: "pending", Reason: reason, Checks: []client.ReviewCIContext{}, ObservedAt: "2026-11-01T00:00:00Z"}
			input := client.CIWatchResult{ProjectID: "project-one", State: "pending", TimedOut: true, Targets: []client.CIWatchTargetResult{item}}
			before, _ := json.Marshal(input)
			canonical := client.AgentReviewCI(client.ReviewSourceCIAssessment{State: "unproven", Reason: reason}).Diagnostic
			out := client.AgentCIWatch(input)
			diagnostic := out.Targets[0].Diagnostic
			if canonical == nil || diagnostic == nil || diagnostic.Explanation != canonical.Explanation || diagnostic.NextAction != canonical.NextAction || out.Targets[0].Phase != "observation_unproven" {
				t.Fatal("watch lost canonical actionable comparison guidance", out)
			}
			if !reflect.DeepEqual(out.Targets[0].CIWatchTargetResult, item) {
				t.Fatal("guidance changed source facts")
			}
			text := diagnostic.Explanation + diagnostic.NextAction
			if strings.Contains(text, item.BaseSHA) || strings.Contains(text, item.ObservedBaseSHA) {
				t.Fatal("PR base values invented stale merge-parent/live-tip diagnostics")
			}
			if reason == "ci_merge_base_mismatch" && (!strings.Contains(diagnostic.NextAction, "reconcile the PR branch") || strings.Contains(diagnostic.NextAction, "Start another bounded CI wait")) {
				t.Fatal("known mismatch still offers only another wait", diagnostic)
			}
			after, _ := json.Marshal(input)
			if string(before) != string(after) {
				t.Fatal("output mutated original response")
			}
		})
	}
	// Acquisition state remains authoritative over stale check-level reasons.
	for _, reason := range []string{"ci_watch_check_pending", "ci_watch_refresh_pending"} {
		item := client.CIWatchTargetResult{State: "pending", Reason: reason, Checks: []client.ReviewCIContext{{Context: "old", State: "unproven", Reason: "ci_merge_base_mismatch"}}}
		out := client.AgentCIWatch(client.CIWatchResult{State: "pending", Targets: []client.CIWatchTargetResult{item}})
		if out.Targets[0].Diagnostic == nil || strings.Contains(out.Targets[0].Diagnostic.Explanation, "test merge") || !strings.Contains(out.Targets[0].Diagnostic.NextAction, "another bounded CI wait") {
			t.Fatal("old comparison refusal overrode current controller refresh", out)
		}
	}
	for _, state := range []string{"passed", "failed", "closed", "superseded", "unconfigured"} {
		out := client.AgentCIWatch(client.CIWatchResult{State: state, Targets: []client.CIWatchTargetResult{{State: state, Reason: "ci_merge_base_mismatch"}}})
		if out.Targets[0].Diagnostic != nil {
			t.Fatal("terminal result gained a pending refusal", out)
		}
	}
}

func TestCIWatchInvalidProviderResponsesKeepCanonicalGuidance(t *testing.T) {
	for _, reason := range []string{"ci_provider_invalid_response_head_results", "ci_provider_invalid_response_merge_results", "ci_provider_invalid_response_results_recheck", "ci_provider_invalid_response_merge_results_recheck", "ci_provider_invalid_response_assessment"} {
		t.Run(reason, func(t *testing.T) {
			item := client.CIWatchTargetResult{State: "pending", Reason: reason}
			out := client.AgentCIWatch(client.CIWatchResult{Targets: []client.CIWatchTargetResult{item}})
			want := client.AgentReviewCI(client.ReviewSourceCIAssessment{State: "unproven", Reason: reason}).Diagnostic
			got := out.Targets[0].Diagnostic
			if want == nil || got == nil || got.Explanation != want.Explanation || got.NextAction != want.NextAction || out.Targets[0].Phase != "observation_unproven" || !reflect.DeepEqual(out.Targets[0].CIWatchTargetResult, item) {
				t.Fatal("canonical invalid-response guidance or wire facts lost", out, want)
			}
		})
	}
	item := client.CIWatchTargetResult{State: "pending", Reason: "unrelated_reason", HeadSHA: strings.Repeat("a", 40)}
	out := client.AgentCIWatch(client.CIWatchResult{Targets: []client.CIWatchTargetResult{item}})
	got := out.Targets[0]
	if got.Phase != "observation_unproven" || got.Diagnostic == nil ||
		!strings.Contains(got.Diagnostic.Explanation, "has not established a current required-CI result") ||
		!strings.HasPrefix(got.Diagnostic.NextAction, "If this is the current head of a queued PR and your login can write, CI's result reaches your inbox by itself") ||
		!strings.Contains(got.Diagnostic.NextAction, "To look again anyway, start another bounded CI wait") ||
		!strings.Contains(got.Diagnostic.NextAction, "verify the original comparison and supply an explicit base_sha") ||
		!reflect.DeepEqual(got.CIWatchTargetResult, item) {
		t.Fatal("unrelated reason lost bounded-wait fallback or changed wire facts", got)
	}
}

func TestCIWatchPendingCommitStatusExplainsEndedWait(t *testing.T) {
	item := client.CIWatchTargetResult{State: "pending", ObservedAt: "2026-11-01T00:00:00Z", Pending: 1, Checks: []client.ReviewCIContext{{Context: "build", State: "pending", CommitStatus: &client.ReviewCICommitStatus{ID: 991, State: "pending"}}}}
	raw := client.CIWatchResult{State: "pending", TimedOut: true, Targets: []client.CIWatchTargetResult{item}}
	out := client.AgentCIWatch(raw)
	d := out.Targets[0].Diagnostic
	if d == nil || !strings.Contains(d.NextAction, "do not rerun CI") || !strings.Contains(d.NextAction, "bounded wait has ended") || !strings.Contains(d.NextAction, "another bounded CI wait") || !reflect.DeepEqual(out.CIWatchResult, raw) {
		t.Fatal("pending status lost advice or mutated facts", out)
	}
}

func TestCIWatchWorkflowMismatchAllowsRegenerationBeforeReconciliation(t *testing.T) {
	for _, historical := range []bool{false, true} {
		_, raw := ciWorkflowFailureSample()
		item := &raw.Targets[0]
		item.Reason = "ci_merge_base_mismatch"
		item.WorkflowAttentionBasis = "head_only_current_comparison_unproven"
		if historical {
			item.WorkflowFailures[0].Basis = "historical_same_head_failure_supersession_unproven"
		}
		out := client.AgentCIWatch(raw)
		d := out.Targets[0].Diagnostic
		if d == nil {
			t.Fatal("missing mismatch diagnostic")
		}
		first, next := strings.Index(d.NextAction, "First allow GitHub to regenerate"), strings.Index(d.NextAction, "If the mismatch persists")
		if first < 0 || next <= first || !strings.Contains(d.NextAction, "stable live base") || !strings.Contains(d.NextAction, "reconcile the actual PR/base") || !reflect.DeepEqual(out.CIWatchResult, raw) {
			t.Fatal("mismatch skipped regeneration or changed facts", d)
		}
	}
}

func TestCIWatchCollectionRacesKeepCanonicalGuidance(t *testing.T) {
	for _, reason := range []string{"ci_provider_observation_changed_assessment", "ci_provider_observation_changed_head_results", "ci_provider_observation_changed_merge_results", "ci_provider_observation_changed_results_recheck", "ci_provider_observation_changed_merge_results_recheck"} {
		t.Run(reason, func(t *testing.T) {
			for _, unproven := range []int64{0, 1} {
				item := client.CIWatchTargetResult{State: "pending", Reason: reason, ObservedAt: "2026-11-01T00:00:00Z", Required: 2, Pending: 1, Unproven: unproven}
				out := client.AgentCIWatch(client.CIWatchResult{Targets: []client.CIWatchTargetResult{item}})
				want := client.AgentReviewCI(client.ReviewSourceCIAssessment{State: "unproven", Reason: reason}).Diagnostic
				got := out.Targets[0].Diagnostic
				if want == nil || got == nil || got.Explanation != want.Explanation || got.NextAction != want.NextAction || out.Targets[0].Phase != "observation_unproven" || !reflect.DeepEqual(out.Targets[0].CIWatchTargetResult, item) {
					t.Fatal("collection race became pending checks or lost canonical guidance/wire facts", out, want)
				}
			}
		})
	}
}

func TestAgentCIWatchShowsObservedPendingStackChecks(t *testing.T) {
	item := client.CIWatchTargetResult{
		PullNumber: 2, HeadSHA: strings.Repeat("a", 40), BaseSHA: strings.Repeat("b", 40),
		ObservedHeadSHA: strings.Repeat("a", 40), ObservedBaseSHA: strings.Repeat("b", 40),
		BaseRef: "develop", GateRef: "develop", Selection: "test_merge", CICommitSHA: strings.Repeat("c", 40),
		ObservedAt: "2026-11-01T00:00:00Z", State: "pending", Reason: "ci_watch_check_pending",
		Required: 1, Pending: 1, Checks: []client.ReviewCIContext{
			{Context: "Required build", State: "pending", Reason: "ci_required_check_pending"},
		},
	}
	raw := client.CIWatchResult{State: "pending", TimedOut: true, Targets: []client.CIWatchTargetResult{item}}
	out := client.AgentCIWatch(raw)
	if !reflect.DeepEqual(out.CIWatchResult, raw) || out.AllTargetsPassed || out.Targets[0].Phase != "checks_pending" ||
		out.Targets[0].Diagnostic == nil || !strings.Contains(out.Targets[0].Diagnostic.Explanation, "GitHub checks still pending as of observed_at") {
		t.Fatalf("lost the observed pending checks or changed the verdict: %+v", out.Targets[0])
	}
	raw.Targets[0].BaseSHA = ""
	if got := client.AgentCIWatch(raw); got.Targets[0].Phase != "checks_pending" || got.AllTargetsPassed {
		t.Fatal("first observed base should establish the comparison")
	}
}

func TestAgentCIWatchMainJobDisplayPreservesJobPhaseAndVerdict(t *testing.T) {
	for _, status := range []string{"queued", "waiting_for_runner", "completed", "not_observed", "running"} {
		t.Run(status, func(t *testing.T) {
			item := client.CIWatchTargetResult{State: "pending", MainJob: &client.CIMainJobObservation{Status: status}}
			raw := client.CIWatchResult{State: "pending", Targets: []client.CIWatchTargetResult{item}}
			out := client.AgentCIWatch(raw)
			target := out.Targets[0]
			if target.Phase != status || target.Diagnostic == nil || out.AllTargetsPassed ||
				!reflect.DeepEqual(out.CIWatchResult, raw) || !reflect.DeepEqual(target.CIWatchTargetResult, item) {
				t.Fatalf("wrong main-job display phase or altered original facts: %+v", target)
			}
		})
	}
}

func TestAgentCIWatchIncompleteObservedPendingFactsRetainUnknownDisplay(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(*client.CIWatchTargetResult)
	}{
		{"changed head", func(x *client.CIWatchTargetResult) { x.ObservedHeadSHA = strings.Repeat("d", 40) }},
		{"changed base", func(x *client.CIWatchTargetResult) { x.ObservedBaseSHA = strings.Repeat("d", 40) }},
		{"missing head", func(x *client.CIWatchTargetResult) { x.ObservedHeadSHA = "" }},
		{"missing base", func(x *client.CIWatchTargetResult) { x.ObservedBaseSHA = "" }},
		{"selection", func(x *client.CIWatchTargetResult) { x.Selection = "head" }},
		{"commit", func(x *client.CIWatchTargetResult) { x.CICommitSHA = "" }},
		{"observed_at", func(x *client.CIWatchTargetResult) { x.ObservedAt = "" }},
		{"pending", func(x *client.CIWatchTargetResult) { x.Pending = 0 }},
		{"failed", func(x *client.CIWatchTargetResult) { x.Failed = 1 }},
		{"unproven", func(x *client.CIWatchTargetResult) { x.Unproven = 1 }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			item := client.CIWatchTargetResult{
				HeadSHA: strings.Repeat("a", 40), BaseSHA: strings.Repeat("b", 40),
				ObservedHeadSHA: strings.Repeat("a", 40), ObservedBaseSHA: strings.Repeat("b", 40),
				Selection: "test_merge", CICommitSHA: strings.Repeat("c", 40),
				ObservedAt: "2026-11-01T00:00:00Z", State: "pending", Reason: "ci_watch_check_pending",
				Required: 1, Pending: 1,
			}
			tc.change(&item)
			raw := client.CIWatchResult{State: "pending", Targets: []client.CIWatchTargetResult{item}}
			out := client.AgentCIWatch(raw)
			target := out.Targets[0]
			if target.Phase != "not_observed" || target.Diagnostic == nil ||
				!strings.Contains(target.Diagnostic.Explanation, "mean unknown") || out.AllTargetsPassed ||
				!reflect.DeepEqual(out.CIWatchResult, raw) || !reflect.DeepEqual(target.CIWatchTargetResult, item) {
				t.Fatalf("incomplete display facts were reclassified or changed: %+v", target)
			}
		})
	}
}

func TestAgentCIWatchBaselineGuidanceRequiresFreshObservation(t *testing.T) {
	for _, state := range []string{"passed", "failed"} {
		t.Run(state, func(t *testing.T) {
			item := client.CIWatchTargetResult{
				PullNumber: 2, HeadSHA: strings.Repeat("a", 40), ObservedBaseSHA: strings.Repeat("b", 40),
				State: state, ObservedAt: "2026-11-01T00:00:00Z",
				ObservationKey: "synthetic_observation", WaitingForChange: true,
			}
			value := client.CIWatchResult{State: "pending", TimedOut: true, Targets: []client.CIWatchTargetResult{item}}
			out := client.AgentCIWatch(value)
			if !reflect.DeepEqual(out.CIWatchResult, value) || !reflect.DeepEqual(out.Targets[0].CIWatchTargetResult, item) {
				t.Fatal("display changed the observed result")
			}
			d := out.Targets[0].Diagnostic
			if d == nil {
				t.Fatal("missing continuation guidance")
			}
			for _, want := range []string{
				"observation_key as after_observation_key",
				"Every new wait requires a fresh observation, even when the key is omitted",
				"may return pending without observed evidence",
				"retain the head pin and workflow selection",
				"observed_base_sha as base_sha",
			} {
				if !strings.Contains(d.NextAction, want) {
					t.Errorf("missing continuation guidance: %s", want)
				}
			}
			if strings.Contains(d.NextAction, "same evidence at once") {
				t.Error("display promised an immediate replay")
			}
		})
	}
}
