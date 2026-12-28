package mcpadapter

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func TestMCPWaitCapShortensAndExplainsWithoutLosingExactIntegers(t *testing.T) {
	for _, requested := range []int{0, 50, 180, 181, 900} {
		args := arguments{reviewSourceWait: requested}
		applied, capped := capParsedToolWait("wait_for_ci", args)
		if applied.reviewSourceWait != min(requested, 180) || (requested > 180 && capped != requested) || (requested <= 180 && capped != 0) || args.reviewSourceWait != requested {
			t.Fatal("cap decision", requested, applied.reviewSourceWait, capped)
		}
	}
	args := arguments{reviewSourceWait: 900, operationStatus: &operationStatusInput{WaitSeconds: 900}}
	capped, requested := capParsedToolWait("review_operation_read", args)
	if requested != 900 || capped.operationStatus.WaitSeconds != 180 || args.operationStatus.WaitSeconds != 900 {
		t.Fatal("typed wait copy changed")
	}
	for _, name := range []string{"job_update", "review_queue_edit"} {
		got, cap := capParsedToolWait(name, args)
		if cap != 0 || got.reviewSourceWait != 900 {
			t.Fatal("unrelated tool capped", name)
		}
	}
	for _, raw := range []string{`{"cursor":"c","wait_seconds":60}`, `{"cursor":"c","wait_seconds":61}`, `{"cursor":"c","wait_seconds":1,"wait_seconds":900}`} {
		_, err := messageWaitArguments(json.RawMessage(raw))
		if (err == nil) != strings.Contains(raw, `"wait_seconds":60`) {
			t.Fatal("endpoint raw validation", raw, err)
		}
	}
	got := noteWaitCap(result(map[string]any{"revision": int64(9007199254740993), "timed_out": true}, false), 900)
	data, err := json.Marshal(got.StructuredContent)
	if err != nil || !strings.Contains(string(data), `"revision":9007199254740993`) || !strings.Contains(string(data), `"applied_seconds":180`) || !strings.Contains(string(data), `"requested_seconds":900`) {
		t.Fatal("wait cap lost result precision", string(data), err)
	}
	failure := resultFailure(invalidArguments())
	if noteWaitCap(failure, 900) != failure || noteWaitCap(nil, 900) != nil {
		t.Fatal("errors modified")
	}
}

func TestWaitCapReportsPolicyCeilingWhenCallerFitsShorterWait(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
	defer cancel()
	args, requested := capParsedToolWait("wait_for_ci", arguments{reviewSourceWait: 900})
	fitted := fitReviewWait(ctx, "wait_for_ci", args)
	if fitted.reviewSourceWait != 0 || requested != 900 {
		t.Fatal("caller deadline did not shorten the capped wait", fitted.reviewSourceWait, requested)
	}
	got := noteWaitCap(result(map[string]any{"timed_out": true}, false), requested)
	data, err := json.Marshal(got.StructuredContent)
	if err != nil || !strings.Contains(string(data), `"applied_seconds":180`) || !strings.Contains(string(data), "policy ceiling") || !strings.Contains(string(data), "remaining caller deadline can shorten the forwarded wait further") {
		t.Fatal("cap notice misstates the forwarded wait", string(data), err)
	}
}

func TestReviewWatchWaitCap(t *testing.T) {
	args, err := reviewWatchArguments([]byte(`{"wait_seconds":900}`))
	if err != nil {
		t.Fatal(err)
	}
	const name = "wait_for_reviews"
	got, requested := capParsedToolWait(name, args)
	dispatch, _ := toolWaitBudgets(name, got)
	if requested != 900 || got.reviewSourceWait != 180 || dispatch < 180*time.Second {
		t.Fatal(requested, got.reviewSourceWait, dispatch)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 12*time.Second)
	defer cancel()
	if fitted := fitReviewWait(ctx, name, got); fitted.reviewSourceWait > 7 {
		t.Fatal("caller deadline ignored", fitted.reviewSourceWait)
	}
	res := noteToolWaitCap(name, result(map[string]any{"timed_out": true}, false), requested)
	data, err := json.Marshal(res.StructuredContent)
	if err != nil || !strings.Contains(string(data), `"wait_capped"`) || !strings.Contains(string(data), `"applied_seconds":180`) || !strings.Contains(string(data), `"requested_seconds":900`) {
		t.Fatal(string(data), err)
	}
}
