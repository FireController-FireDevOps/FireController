package mcpadapter

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestMCPWaitCapShortensAndExplains(t *testing.T) {
	for raw, want := range map[string]int{`{"cursor":"c","wait_seconds":900}`: 900, `{"wait_seconds":180}`: 180, `{"wait_seconds":91}`: 91, `{"wait_seconds":90}`: 0, `{"wait_seconds":901}`: 0, `{"wait_seconds":"x"}`: 0, `{"cursor":"a","cursor":"b","wait_seconds":300}`: 0, `{}`: 0} {
		out, requested := capToolWait(mcpWaitCeilingSeconds, json.RawMessage(raw))
		if requested != want {
			t.Fatal("cap decision", raw, requested)
		}
		var fields map[string]any
		_ = json.Unmarshal(out, &fields)
		if want > 0 && (fields["wait_seconds"] != float64(mcpWaitCeilingSeconds) || raw == `{"cursor":"c","wait_seconds":900}` && fields["cursor"] != "c") {
			t.Fatal("capped arguments", string(out))
		}
		if want == 0 && string(out) != raw {
			t.Fatal("uncapped arguments changed", string(out))
		}
	}
	noted := noteWaitCap(result(map[string]any{"timed_out": true}, false), 900, mcpWaitCeilingSeconds)
	fields := noted.StructuredContent.(map[string]any)
	capped, _ := fields["wait_capped"].(map[string]any)
	if fields["timed_out"] != true || capped["requested_seconds"] != 900 || capped["applied_seconds"] != mcpWaitCeilingSeconds || capped["next_action"] == "" {
		t.Fatal("capped result lacks its note", fields)
	}
	failure := resultFailure(invalidArguments())
	if noteWaitCap(failure, 900, mcpWaitCeilingSeconds) != failure || noteWaitCap(nil, 900, mcpWaitCeilingSeconds) != nil {
		t.Fatal("errors must stay unchanged")
	}
	_ = (*mcp.CallToolResult)(noted)
}

// The connector's clock starts before the tool and ends after the last read.
// Exercise a full quiet interval without making the suite wait for minutes.
func TestMCPFullWaitLeavesTimeForFinalRead(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		host, cancelHost := context.WithTimeout(t.Context(), 120*time.Second)
		defer cancelHost()
		request, cancelRequest := context.WithTimeout(t.Context(), remoteLifetime)
		defer cancelRequest()
		time.Sleep(time.Second) // connector authentication
		time.Sleep(time.Second) // project selection
		ceiling := toolWaitCeiling("wait_for_ci")
		raw, requested := capToolWait(ceiling, json.RawMessage(`{"wait_seconds":180,"targets":[{"pull_number":2,"head_sha":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"}]}`))
		args, err := parseArguments("wait_for_ci", raw)
		if err != nil {
			t.Fatal(err)
		}
		// The host deadline is invisible to the server.
		ctx, cancel := toolCallContext(t.Context(), &connectorRequest{lifetime: request}, toolCallBudget("wait_for_ci", args))
		defer cancel()
		time.Sleep(time.Second) // identity bootstrap
		wait := fitReviewWait(ctx, "wait_for_ci", args).reviewSourceWait
		time.Sleep(time.Duration(wait) * time.Second)
		time.Sleep(4 * time.Second) // slow final authorization and CI read
		if ctx.Err() != nil || wait != 90 {
			t.Fatal("full wait or final read cut short", wait, ctx.Err())
		}
		time.Sleep(remoteAuthBudget) // final access check
		response := noteWaitCap(result(map[string]any{"timed_out": true}, false), requested, ceiling)
		time.Sleep(remoteWriteBudget)
		if host.Err() != nil || request.Err() != nil || response.StructuredContent.(map[string]any)["wait_capped"] == nil {
			t.Fatal("lost capped timeout", wait, host.Err(), request.Err())
		}
	})
}

func TestReviewWatchWaitCap(t *testing.T) {
	const name = "wait_for_reviews"
	ceiling := toolWaitCeiling(name)
	raw, requested := capToolWait(ceiling, json.RawMessage(`{"wait_seconds":900}`))
	got, err := reviewWatchArguments(raw)
	if err != nil {
		t.Fatal(err)
	}
	dispatch, _ := toolWaitBudgets(name, got)
	if requested != 900 || got.reviewSourceWait != 90 || dispatch < 90*time.Second {
		t.Fatal(requested, got.reviewSourceWait, dispatch)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 12*time.Second)
	defer cancel()
	if fitted := fitReviewWait(ctx, name, got); fitted.reviewSourceWait > 7 {
		t.Fatal("caller deadline ignored", fitted.reviewSourceWait)
	}
	res := noteWaitCap(result(map[string]any{"timed_out": true}, false), requested, ceiling)
	data, err := json.Marshal(res.StructuredContent)
	if err != nil || !strings.Contains(string(data), `"wait_capped"`) || !strings.Contains(string(data), `"applied_seconds":90`) || !strings.Contains(string(data), `"requested_seconds":900`) {
		t.Fatal(string(data), err)
	}
}
