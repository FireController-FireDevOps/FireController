package client

import "testing"

func TestHostWakeAttentionAcceptsPopulatedServerWire(t *testing.T) {
	var page HostWakeAttentionPage
	body := []byte(`{"items":[{"worker_id":"scout","kind":"codex","target":"thread","claim_generation":100,"sequence":101,"event_type":"message.sent"}],"next_cursor":"opaque","has_more":false}`)
	if err := decodeHostWakeAttention(body, &page); err != nil {
		t.Fatalf("cannot decode populated host attention: %v", err)
	}
	if len(page.Items) != 1 || page.Items[0].WorkerID != "scout" ||
		page.Items[0].ClaimGeneration != 100 || page.Items[0].Sequence != 101 {
		t.Fatalf("unexpected populated host attention page: %+v", page)
	}
}

func TestHostWakeJobIdentityAcceptsCurrentAndLegacyReadyFrames(t *testing.T) {
	for _, tc := range []struct {
		kind, id string
		want     bool
	}{
		{"job.ready", "job-42", true},
		{"job.ready", "", true},
		{"message.sent", "", true},
		{"message.sent", "job-42", false},
	} {
		if got := validHostWakeJobIdentity(HostWakeAttentionItem{EventType: tc.kind, JobID: tc.id}); got != tc.want {
			t.Fatalf("%+v: accepted=%t", tc, got)
		}
	}
}
