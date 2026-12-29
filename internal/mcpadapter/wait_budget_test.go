package mcpadapter

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/client"
)

func TestModelWaitBoundsAndIdentityBudget(t *testing.T) {
	parsers := map[string]struct {
		parse func(json.RawMessage) (arguments, error)
		input map[string]any
	}{
		"wait_for_messages": {messageWaitArguments, map[string]any{"cursor": "cursor"}},
		"review_start": {func(raw json.RawMessage) (arguments, error) {
			return reviewRunArguments("review_start", raw)
		}, map[string]any{"channel": "hosted", "idempotency_key": "start"}},
		"review_selection_read": {func(raw json.RawMessage) (arguments, error) {
			return reviewRunArguments("review_selection_read", raw)
		}, map[string]any{"selection_id": "review_selection_" + strings.Repeat("a", 32)}},
		"review_operation_read": {func(raw json.RawMessage) (arguments, error) {
			return parseArguments("review_operation_read", raw)
		}, map[string]any{"operation_id": "review_operation_" + strings.Repeat("a", 32)}},
		"review_request": {func(raw json.RawMessage) (arguments, error) {
			return reviewControlArguments("review_request", raw)
		}, map[string]any{"pull_number": 2, "head_sha": strings.Repeat("a", 40), "expected_configuration_revision": 1, "idempotency_key": "request", "channel": "hosted"}},
		"review_source_refresh": {func(raw json.RawMessage) (arguments, error) {
			return reviewControlArguments("review_source_refresh", raw)
		}, map[string]any{"pull_number": 2, "head_sha": strings.Repeat("a", 40), "expected_configuration_revision": 1, "idempotency_key": "source"}},
		"review_checkpoint_publish": {func(raw json.RawMessage) (arguments, error) {
			return checkpointArguments("review_checkpoint_publish", raw)
		}, map[string]any{"evidence_id": "review_evidence_" + strings.Repeat("a", 32), "expected_revision": 0, "idempotency_key": "publish"}},
		"review_checkpoint_recover": {func(raw json.RawMessage) (arguments, error) {
			return checkpointArguments("review_checkpoint_recover", raw)
		}, map[string]any{"publication_id": "review_publication_" + strings.Repeat("a", 32), "expected_revision": 1, "idempotency_key": "recover"}},
	}
	definitions := append([]definition{messageWaitDefinition()}, reviewExecutionDefinitions()...)
	definitions = append(definitions, checkpointDefinitions()...)
	definitions = append(definitions, reviewRunDefinitions()...)
	definitions = append(definitions, existingManagementDefinitions()...)
	for name, test := range parsers {
		t.Run(name, func(t *testing.T) {
			for _, wait := range []int{0, 60, 900, 901} {
				test.input["wait_seconds"] = wait
				raw, err := json.Marshal(test.input)
				if err != nil {
					t.Fatal(err)
				}
				_, err = test.parse(raw)
				if (err == nil) != (wait <= maxToolWaitSeconds && (name != "wait_for_messages" || wait > 0)) {
					t.Fatalf("wait %d: error=%v; finite tool wait bounds changed", wait, err)
				}
			}
			found := false
			for _, definition := range definitions {
				if definition.name == name {
					found = true
					properties := definition.schema["properties"].(map[string]any)
					if maximum := properties["wait_seconds"].(map[string]any)["maximum"]; maximum != maxToolWaitSeconds {
						t.Fatal("discovery advertises unsafe wait maximum", maximum)
					}
				}
			}
			if !found {
				t.Fatal("tool missing from discovery")
			}
		})
	}
	for _, name := range []string{"wait_for_messages", "review_start", "review_selection_read", "review_request", "review_operation_read", "review_source_refresh", "review_checkpoint_publish", "review_checkpoint_recover"} {
		args := arguments{messageWaitSeconds: 900, reviewSourceWait: 900}
		if got := toolCallBudget(name, args); got != 915*time.Second {
			t.Fatal("quiet wait lacks identity and response headroom", name, got)
		}
	}
	if got := toolCallBudget("workers_list", arguments{}); got != 15*time.Second {
		t.Fatal("ordinary call budget changed", got)
	}
	if client.MessageWaitDefaultSeconds != 300 || client.MessageWaitMaxSeconds != 900 || client.ValidateMessageWait("cursor", 100, 900) != nil || client.ValidateReviewSourceWait(900) != nil {
		t.Fatal("CLI/client wait bounds diverged")
	}
	args, err := messageWaitArguments(json.RawMessage(`{"cursor":"cursor"}`))
	if err != nil || args.messageWaitSeconds != 90 {
		t.Fatal("inbox default changed", args.messageWaitSeconds, err)
	}
}

func TestMCPWaitBudgetsFitConnector(t *testing.T) {
	for _, name := range []string{"wait_for_messages", "wait_for_ci", "wait_for_reviews", "actions_run_read", "review_start", "review_selection_read", "review_request", "review_operation_read", "review_source_refresh", "review_checkpoint_publish", "review_checkpoint_recover"} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				start := time.Now()
				request, cancel := context.WithTimeout(t.Context(), remoteLifetime)
				defer cancel()
				time.Sleep(2 * remoteAuthBudget) // authentication, then project selection

				seconds := toolWaitCeiling(name)
				args := arguments{messageWaitSeconds: seconds, reviewSourceWait: seconds}
				args.actionsRunDiagnostic.WaitSeconds = seconds
				ctx, stop := toolCallContext(t.Context(), &connectorRequest{lifetime: request}, toolCallBudget(name, args))
				end, ok := ctx.Deadline()
				defer stop()
				if !ok || end.Sub(start)+remoteAuthBudget+remoteWriteBudget != 110*time.Second {
					t.Errorf("%s fails to reserve the final access check and delivery: tool ends at %s", name, end.Sub(start))
				}
				// Spend the full ten seconds verifying identity before forwarding.
				time.Sleep(10 * time.Second)
				fitted := fitReviewWait(ctx, name, args)
				got, want := fitted.reviewSourceWait, 79
				switch name {
				case "wait_for_messages":
					got = fitted.messageWaitSeconds
				case "actions_run_read":
					got, want = fitted.actionsRunDiagnostic.WaitSeconds, 39
				}
				if got != want {
					t.Errorf("%s forwarded %ds after slow setup, want %ds", name, got, want)
				}
			})
		})
	}
}

func TestActionsWaitReservesRemainingServiceSetupAndFinalRead(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		for _, tc := range []struct {
			remaining       time.Duration
			requested, want int
		}{
			{95 * time.Second, 70, 50},
			{45 * time.Second, 70, 0},
			{44 * time.Second, 70, 0},
			{115 * time.Second, 70, 70},
			{95 * time.Second, 0, 0},
		} {
			ctx, cancel := context.WithTimeout(t.Context(), tc.remaining)
			args := arguments{reviewSourceWait: 11}
			args.actionsRunDiagnostic = client.ActionsRunDiagnosticOptions{RunID: 4, RunAttempt: 2, Limit: 10, WaitSeconds: tc.requested}
			got := fitReviewWait(ctx, "actions_run_read", args)
			cancel()
			want := args.actionsRunDiagnostic
			want.WaitSeconds = tc.want
			if got.actionsRunDiagnostic != want || got.reviewSourceWait != args.reviewSourceWait {
				t.Errorf("remaining=%s wait=%d got=%+v want=%+v", tc.remaining, tc.requested, got.actionsRunDiagnostic, want)
			}
		}
	})
}
