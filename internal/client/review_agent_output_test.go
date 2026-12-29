package client

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
)

func TestAgentSelectionSourceHoldIsBoundedAndNeverReplacesChild(t *testing.T) {
	reasons := []string{"pull_draft", "source_budget_exhausted", "source_fetch_timeout", "source_rate_limited", "source_unauthorized", "source_not_found", "source_response_invalid", "source_provider_unavailable", "source_unavailable", "PRIVATE_PROVIDER_DETAIL"}
	for _, reason := range reasons {
		for _, state := range []string{"held", "queued", "selecting", "selected", "empty"} {
			for _, child := range []bool{false, true} {
				raw := ReviewRunState{Selection: ReviewRunSelection{ID: "original_selection", ProjectID: "original_project", ActorID: "original_actor", WorkerID: "original_worker", Channel: "cli", State: state, Reason: reason, ConfigurationRevision: 7, PolicyRevision: 2, ExpectedPullNumber: 3365, Revision: 3, CreatedAt: "original_creation", UpdatedAt: "original_check"}}
				if child {
					raw.Selection.OperationID = "original_operation"
					raw.Operation = &ReviewOperation{ID: "original_operation", State: "active", Channel: "cli"}
				}
				got := AgentReviewSelection(raw)
				want := state == "held" && !child && reason != "PRIVATE_PROVIDER_DETAIL"
				if !reflect.DeepEqual(got.ReviewRunState, raw) || (got.Diagnostic != nil) != want {
					t.Fatal("selection explanation changed facts or suggested replacement", state, reason, child)
				}
				if !want {
					continue
				}
				phrases := []string{"terminal and has no child", "After addressing", "if the review remains authorized", "new key and current configuration", "old key replays", "pending selections and selected child", "No round reset or extra grant"}
				if reason == "pull_draft" {
					phrases = []string{"After marking the PR ready for review", "if this review remains authorized", "new key and current configuration/head", "old key replays this terminal hold", "Do not reset rounds, grant extra reviews or retry automatically", "normal admission and provider checks"}
					for _, phrase := range []string{"GitHub Draft", "initial review readiness", "does not erase earned review progress"} {
						if !strings.Contains(got.Diagnostic.Explanation, phrase) {
							t.Fatal("draft guidance lost retained progress", phrase)
						}
					}
				}
				for _, phrase := range phrases {
					if !strings.Contains(got.Diagnostic.NextAction, phrase) {
						t.Fatal("unsafe selection recovery", phrase)
					}
				}
				if reason == "source_unavailable" && !strings.Contains(got.Diagnostic.Explanation, "did not retain its exact failure cause") {
					t.Fatal("historical cause was invented")
				}
				body, err := json.Marshal(got)
				if err != nil || len(body) > 2048 || strings.Contains(string(body), "PRIVATE_PROVIDER_DETAIL") {
					t.Fatal("selection output overbudget or leaked source detail", err)
				}
				direct := AgentReviewRunResult(ReviewRunResult{Result: &raw})
				if !reflect.DeepEqual(direct, got) {
					t.Fatal("start response and retained read disagree")
				}
			}
		}
	}
	// Even malformed half-links must not produce a replacement hint.
	for _, reason := range []string{"pull_draft", "source_budget_exhausted"} {
		for _, raw := range []ReviewRunState{{Selection: ReviewRunSelection{State: "held", Reason: reason, OperationID: "retained_child"}}, {Selection: ReviewRunSelection{State: "held", Reason: reason}, Operation: &ReviewOperation{ID: "retained_child"}}} {
			if AgentReviewSelection(raw).Diagnostic != nil {
				t.Fatal("half-linked selection got replacement guidance")
			}
		}
	}
}

func TestPausedReviewGuidanceRequiresRecordedDeadline(t *testing.T) {
	for _, channel := range []string{"cli", "hosted"} {
		absent := operationWaitDiagnostic(&ReviewOperationWait{Paused: true}, channel)
		if !strings.Contains(absent.Explanation, "no retry deadline is recorded") || strings.Contains(absent.Explanation, "retry deadline and review intent are retained") {
			t.Fatal(channel, absent)
		}
		present := operationWaitDiagnostic(&ReviewOperationWait{Paused: true, RetryNotBefore: "2026-11-09T09:00:00Z"}, channel)
		if strings.Contains(present.Explanation, "no retry deadline is recorded") {
			t.Fatal(channel, present)
		}
	}
}

func TestQueuedGuidanceRequiresMatchingChannel(t *testing.T) {
	for _, tc := range []struct{ cause, channel string }{{"cli_quota_wait", "hosted"}, {"cli_draft_wait", "hosted"}, {"hosted_prior_cooldown", "cli"}} {
		full := ReviewOperation{Channel: tc.channel, State: "queued", queuedCause: tc.cause}
		compact := ReviewOperationStatus{Channel: tc.channel, State: "queued", queuedCause: tc.cause}
		if AgentReviewOperation(full).Diagnostic != nil || AgentReviewOperationStatus(compact).Diagnostic != nil {
			t.Fatal(tc)
		}
	}
}

func TestReviewSizeHoldKeepsTheConfiguredLimit(t *testing.T) {
	for _, channel := range []string{"cli", "hosted"} {
		value := ReviewOperationStatus{Channel: channel, State: "held", Reason: "project_file_limit", NextAction: "read_diagnostics"}
		hint := AgentReviewOperationStatus(value).Diagnostic
		if hint == nil || !strings.Contains(hint.NextAction, "split") || strings.Contains(hint.NextAction, "override") {
			t.Fatal(hint)
		}
		value.State = "active"
		if AgentReviewOperationStatus(value).Diagnostic != nil {
			t.Fatal("active review gained hold advice")
		}
	}
}

func TestAgentCompositeCIDiagnosticsPreserveFactsAndFlatReceipts(t *testing.T) {
	for _, state := range []string{"unproven", "pending", "satisfied", "held"} {
		for _, reason := range []string{"ci_merge_base_mismatch", "ci_provider_observation_changed_assessment", "ci_provider_observation_changed_head_results", "ci_provider_invalid_response_assessment", "ci_provider_invalid_response_head_results", "unknown"} {
			ci := ReviewSourceCISummary{State: state, Reason: reason, Required: 0}
			readiness := ReviewSourceReadinessAssessment{State: "held", Reasons: []string{"ci_unproven"}, CI: ci}
			operation := ReviewSourceOperation{ID: "original", Revision: 3, State: "completed", CI: &ci}
			wantHint := state == "unproven" && reason != "unknown"
			for _, value := range []struct{ raw, output any }{
				{readiness, AgentReviewReadiness(readiness)},
				{operation, AgentReviewSourceOperation(operation)},
				{operation, AgentReviewSourceResult(ReviewSourceResult{Operation: &operation})},
			} {
				body, err := json.Marshal(value.output)
				if err != nil || len(body) > 4096 {
					t.Fatal("unbounded composite output", err)
				}
				var got, want map[string]json.RawMessage
				if json.Unmarshal(body, &got) != nil {
					t.Fatal(string(body))
				}
				if (got["ci_diagnostic"] != nil) != wantHint {
					t.Fatal("missing or invented CI diagnostic", string(body))
				}
				delete(got, "ci_diagnostic")
				original, _ := json.Marshal(value.raw)
				_ = json.Unmarshal(original, &want)
				if !reflect.DeepEqual(got, want) {
					t.Fatal("diagnostic changed retained facts", string(body))
				}
			}
		}
	}
	if AgentReviewSourceOperation(ReviewSourceOperation{State: "queued"}).CIDiagnostic != nil {
		t.Fatal("invented CI for queued operation")
	}
	receipt := &ReviewRequestReceipt{ID: "original", State: "queued", Revision: 1}
	value := ReviewSourceResult{Receipt: receipt}
	before, _ := json.Marshal(value)
	after, err := json.Marshal(AgentReviewSourceResult(value))
	if err != nil || string(before) != string(after) {
		t.Fatal("changed flat pending receipt", string(after), err)
	}
	for _, invalid := range []ReviewSourceResult{{}, {Receipt: receipt, Operation: &ReviewSourceOperation{}}} {
		if _, err := json.Marshal(AgentReviewSourceResult(invalid)); err == nil {
			t.Fatal("accepted invalid result combination")
		}
	}
}

func TestAgentCompletedCaptureBlockedExplainsRetainedEvidenceWithoutChangingStatus(t *testing.T) {
	for _, channel := range []string{"cli", "hosted"} {
		t.Run(channel, func(t *testing.T) {
			t.Parallel()
			blocked := ReviewOperationStatus{
				ID: "review_operation_" + strings.Repeat("a", 32), AttemptID: "review_attempt_" + strings.Repeat("b", 32),
				EvidenceID: "review_evidence_" + strings.Repeat("c", 32), Channel: channel, State: "completed",
				Stage: "capture_blocked", NextAction: "contact_controller_owner",
			}
			out := AgentReviewOperationStatus(blocked)
			if out.ReviewOperationStatus != blocked || out.Diagnostic == nil ||
				!strings.Contains(out.Diagnostic.Explanation, "does not establish a complete review") ||
				!strings.Contains(out.Diagnostic.NextAction, "original operation, attempt and evidence IDs") ||
				!strings.Contains(out.Diagnostic.NextAction, "or start a replacement") {
				t.Fatal("blocked capture lost original status or suggested treating it as complete", out)
			}
			ready := blocked
			ready.Stage, ready.NextAction = "evidence_ready", "read_evidence"
			if got := AgentReviewOperationStatus(ready); got.ReviewOperationStatus != ready || got.Diagnostic != nil {
				t.Fatal("complete retained evidence received a capture-blocked diagnostic", got)
			}
			unknown := blocked
			unknown.Stage, unknown.EvidenceID = "unknown", ""
			if got := AgentReviewOperationStatus(unknown); got.ReviewOperationStatus != unknown || got.Diagnostic != nil {
				t.Fatal("missing evidence was incorrectly described as retained", got)
			}
		})
	}
}

func TestRetainedSourceRetryKeepsCurrentQueueDiagnostic(t *testing.T) {
	const retained = " The recorded source-retry deadline is retained; it is not a promised start time."
	wait := &ReviewOperationWait{SourceRetry: &ReviewSourceRetry{}}
	for _, tc := range []struct{ cause, channel string }{
		{"project_paused", "hosted"},
		{"automation_authorization_changed", "hosted"},
		{"reservation_busy", "hosted"},
		{"queue_order", "hosted"},
		{"queue_order_check", "hosted"},
		{"hosted_prior_cooldown", "hosted"},
		{"cli_draft_wait", "cli"},
		{"cli_quota_wait", "cli"},
	} {
		t.Run(tc.cause, func(t *testing.T) {
			want := queuedOperationDiagnostic(tc.cause)
			want.Explanation += retained
			got := retainedWaitDiagnostic(wait, tc.channel, "queued", "", tc.cause, nil, nil, 0)
			if !reflect.DeepEqual(got, want) {
				t.Errorf("existing queue diagnostic not retained for %s", tc.cause)
			}
		})
	}
	for _, tc := range []struct{ cause, channel string }{
		{"", "hosted"}, {"unknown_current_cause", "hosted"}, {"cooldown", "hosted"},
		{"awaiting_scheduler", "hosted"}, {"cli_quota_wait", "hosted"},
	} {
		want := operationWaitDiagnostic(wait, tc.channel)
		got := retainedWaitDiagnostic(wait, tc.channel, "queued", "source_rate_limit_wait", tc.cause, nil, nil, 0)
		if !reflect.DeepEqual(got, want) {
			t.Errorf("retained retry display changed for %q", tc.cause)
		}
	}
	paused := &ReviewOperationWait{SourceRetry: &ReviewSourceRetry{}, Paused: true}
	want := operationWaitDiagnostic(paused, "hosted")
	got := retainedWaitDiagnostic(paused, "hosted", "queued", "", "queue_order", nil, nil, 0)
	if !reflect.DeepEqual(got, want) {
		t.Error("explicit operation pause lost precedence")
	}
}

func TestDeploymentDrainPreservesExplicitPauseDisplay(t *testing.T) {
	for _, wait := range []*ReviewOperationWait{
		{Paused: true},
		{Paused: true, SourceRetry: &ReviewSourceRetry{}},
	} {
		want := operationWaitDiagnostic(wait, "hosted")
		want.Explanation += " The controller is also draining new dispatch for deployment."
		want.NextAction += " Deployment completion does not resume this paused operation."
		full := ReviewOperation{State: "queued", Channel: "hosted", Wait: wait, deploymentDraining: true}
		compact := ReviewOperationStatus{State: "queued", Channel: "hosted", NextAction: "resume_or_cancel", Wait: wait, deploymentDraining: true}
		selection := ReviewRunState{Selection: ReviewRunSelection{State: "selected"}, Operation: &full}
		gotFull := AgentReviewOperation(full)
		gotCompact := AgentReviewOperationStatus(compact)
		gotSelection := AgentReviewSelection(selection)
		if !reflect.DeepEqual(gotFull.ReviewOperation, full) || !reflect.DeepEqual(gotFull.Diagnostic, want) {
			t.Error("full paused operation lost original facts or combined guidance")
		}
		if !reflect.DeepEqual(gotCompact.ReviewOperationStatus, compact) || !reflect.DeepEqual(gotCompact.Diagnostic, want) {
			t.Error("compact paused operation lost original facts, action or combined guidance")
		}
		if !reflect.DeepEqual(gotSelection.ReviewRunState, selection) || !reflect.DeepEqual(gotSelection.Operation, &gotFull) ||
			!reflect.DeepEqual(gotSelection.Operation.Diagnostic, want) {
			t.Error("selected paused operation lost original facts or combined guidance")
		}
	}
	unpaused := ReviewOperationStatus{State: "queued", Channel: "hosted", NextAction: "wait", deploymentDraining: true}
	got := AgentReviewOperationStatus(unpaused)
	if got.NextAction != "wait_for_deployment" || !reflect.DeepEqual(got.Diagnostic, deploymentDrainDiagnostic()) {
		t.Error("unpaused drain guidance changed")
	}
}
