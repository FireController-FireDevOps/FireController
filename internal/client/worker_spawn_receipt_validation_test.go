package client

import (
	"testing"

	"github.com/FireController-FireDevOps/FireController/internal/workerspawn"
)

func TestWorkerSpawnReceiptRejectsNonNativeChatID(t *testing.T) {
	const native = "01a1fb81-dc7a-7f33-bdee-000000000009"
	for _, kind := range []string{"codex", "claude"} {
		t.Run(kind, func(t *testing.T) {
			req := workerspawn.Request{Host: "DevHost", Kind: kind, JobID: "job_fixture"}
			for _, tc := range []struct {
				state, reason, id string
				valid             bool
			}{
				{"started", "", native, true},
				{"started", "", workerspawn.ChatIDPlaceholder, false},
				{"started", "", "chat-id", false},
				{"started", "", "", false},
				{"pending", "", "", true},
				{"claimed", "", "", true},
				{"failed", workerspawn.SettingsMismatch, "", true},
				{"failed", workerspawn.SettingsMismatch, native, true},
				{"failed", workerspawn.SettingsMismatch, workerspawn.ChatIDPlaceholder, false},
				{"failed", "directory_unavailable", "", true},
				{"unknown", "launch_unconfirmed", "", true},
				{"unknown", "launch_unconfirmed", native, true},
				{"unknown", "launch_unconfirmed", workerspawn.ChatIDPlaceholder, false},
			} {
				r := workerspawn.Receipt{LaunchID: "worker_launch_fixture", WorkerID: "worker_fixture",
					JobID: req.JobID, Host: "devhost", Kind: kind, State: tc.state, Reason: tc.reason, ChatID: tc.id}
				if got := validWorkerSpawnReceipt(req, r); got != tc.valid {
					t.Errorf("state=%q reason=%q id=%q valid=%t want %t", tc.state, tc.reason, tc.id, got, tc.valid)
				}
			}
		})
	}
}
