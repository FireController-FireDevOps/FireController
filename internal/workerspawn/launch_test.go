package workerspawn

import "testing"

func TestLaunchChatIDValidation(t *testing.T) {
	for _, tc := range []struct {
		name, id string
		valid    bool
	}{
		{"placeholder", ChatIDPlaceholder, false},
		{"codex variable", "CODEX_THREAD_ID", false},
		{"claude variable", "CLAUDE_CODE_SESSION_ID", false},
		{"opaque token", "chat-id", false},
		{"empty", "", false},
		{"native UUID", "01a1fb81-dc7a-7f33-bdee-000000000009", true},
		{"uppercase UUID", "A1A1FB81-DC7A-7F33-BDEE-000000000009", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			reg := WakeRegistration{Host: "host", Claim: "claim", ChatID: tc.id, ExpectedJobRevision: 1}
			if got := reg.Valid(); got != tc.valid {
				t.Fatalf("registration valid=%t want %t", got, tc.valid)
			}
			for _, reason := range []string{"", "launch_unconfirmed", SettingsMismatch, "directory_unavailable", ProjectCheckoutMissing} {
				f := Finish{Host: "host", Claim: "claim", ChatID: tc.id, Reason: reason}
				want := tc.valid
				switch reason {
				case "launch_unconfirmed", SettingsMismatch:
					want = tc.valid || tc.id == ""
				case "directory_unavailable", ProjectCheckoutMissing:
					want = tc.id == ""
				}
				if got := f.Valid(); got != want {
					t.Errorf("finish reason=%q valid=%t want %t", reason, got, want)
				}
			}
		})
	}
}
