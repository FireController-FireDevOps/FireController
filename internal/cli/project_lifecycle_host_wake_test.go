package cli

import "testing"

func TestLifecycleHostWakeClaimFlag(t *testing.T) {
	for _, tc := range []struct {
		kind, flag        string
		allowed, enrolled bool
	}{
		{"codex", "", true, false},
		{"codex", "--host-wake", true, true},
		{"claude", "--host-wake", false, false},
		{"codex", "--host-wake=true", false, false},
	} {
		args := []string{"--kind", tc.kind, "--target", "01a1fb81-dc7a-7f33-bdee-000000000001", "--host", "desktop", "--key", "test"}
		if tc.flag != "" {
			args = append(args, tc.flag)
		}
		got, ok := parseLifecycle("workers wake-claim", args)
		if ok != tc.allowed || (ok && got.claim.HostWake != tc.enrolled) {
			t.Fatalf("%q %q: parse=%t, claim=%+v", tc.kind, tc.flag, ok, got)
		}
	}
}

func TestWakeClaimReadsTheChatItRunsIn(t *testing.T) {
	const codex, claude = "01a1fb81-dc7a-7f33-bdee-000000000001", "01a1fb81-dc7a-7f33-bdee-000000000002"
	for _, tc := range []struct {
		name, codex, claude string
		args                []string
		kind, target        string
	}{
		{"codex chat", codex, "", nil, "codex", codex},
		{"claude chat", "", claude, nil, "claude", claude},
		{"kind named", codex, claude, []string{"--kind", "claude"}, "claude", claude},
		{"both and no kind", codex, claude, nil, "", ""},
		{"outside a chat", "", "", nil, "", ""},
		{"target given", codex, "", []string{"--kind", "codex", "--target", claude}, "codex", claude},
	} {
		t.Setenv("CODEX_THREAD_ID", tc.codex)
		t.Setenv("CLAUDE_CODE_SESSION_ID", tc.claude)
		got, ok := parseLifecycle("workers wake-claim", append([]string{"--key", "test"}, tc.args...))
		if ok != (tc.kind != "") || ok && (got.claim.Kind != tc.kind || got.claim.Target != tc.target || got.claim.Host == "") {
			t.Errorf("%s: parse=%t, got=%+v", tc.name, ok, got)
		}
	}
}
