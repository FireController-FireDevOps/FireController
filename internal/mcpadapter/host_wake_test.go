package mcpadapter

import (
	"errors"
	"strings"
	"testing"
)

func TestHostWakeClaimToolOptIn(t *testing.T) {
	name := "worker_wake_location_claim"
	for _, tc := range []struct {
		raw              string
		wanted, rejected bool
	}{
		{`{"idempotency_key":"k","kind":"codex","host":"test-host","target":"01a1fb81-dc7a-7f33-bdee-000000000001"}`, false, false},
		{`{"idempotency_key":"k","kind":"codex","host":"test-host","target":"01a1fb81-dc7a-7f33-bdee-000000000001","host_wake":true}`, true, false},
		{`{"idempotency_key":"k","kind":"claude","host":"test-host","target":"01a1fb81-dc7a-7f33-bdee-000000000001","host_wake":true}`, false, true},
		{`{"idempotency_key":"k","kind":"codex","host":"test-host","target":"01a1fb81-dc7a-7f33-bdee-000000000001","host_wake":"true"}`, false, true},
	} {
		args, err := wakeLocationArguments(name, []byte(tc.raw))
		if (err != nil) != tc.rejected || err == nil && args.wakeLocation.HostWake != tc.wanted {
			t.Fatalf("claim %s: opt-in=%t, err=%v", tc.raw, args.wakeLocation.HostWake, err)
		}
	}
	for _, def := range wakeLocationDefinitions() {
		if def.name == name {
			properties := def.schema["properties"].(map[string]any)
			field, ok := properties["host_wake"].(map[string]any)
			if !ok || field["type"] != "boolean" {
				t.Fatalf("optional host wake boolean absent: %v", properties)
			}
			return
		}
	}
	t.Fatal("claim tool absent")
}

func TestWakeClaimPlaceholderSaysHowToFindTheChatID(t *testing.T) {
	for kind, variable := range map[string]string{"codex": "$CODEX_THREAD_ID", "claude": "$CLAUDE_CODE_SESSION_ID"} {
		_, err := wakeLocationArguments("worker_wake_location_claim", []byte(`{"idempotency_key":"k","kind":"`+kind+`","host":"h","target":"`+variable+`"}`))
		var refusal *Diagnostic
		if !errors.As(err, &refusal) || !strings.Contains(refusal.Message, `echo "`+variable+`"`) {
			t.Fatalf("%s placeholder refusal: %v", kind, err)
		}
	}
}
