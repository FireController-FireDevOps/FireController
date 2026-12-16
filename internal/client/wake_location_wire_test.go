package client

import (
	"encoding/json"
	"testing"
)

func TestDecodeWakeLocationWire(t *testing.T) {
	for _, tc := range []struct {
		name, body string
		ok         bool
		want       WakeLocation
	}{
		{"never claimed", `{"worker_id":"worker","revision":0}`, true, WakeLocation{WorkerID: "worker"}},
		{"cleared", `{"worker_id":"worker","revision":3}`, true, WakeLocation{WorkerID: "worker", Revision: 3}},
		{"present", `{"worker_id":"worker","revision":3,"kind":"codex","host":"machine","target":"chat","claimed_at":"2026-12-14T00:00:00Z","host_wake":true}`, true, WakeLocation{WorkerID: "worker", Revision: 3, WakeLocationClaim: WakeLocationClaim{"codex", "machine", "chat"}, ClaimedAt: "2026-12-14T00:00:00Z", HostWake: true}},
		{"retained maintenance only", `{"worker_id":"worker","revision":3,"kind":"codex","host":"machine","target":"-archived-thread"}`, true, WakeLocation{WorkerID: "worker", Revision: 3, WakeLocationClaim: WakeLocationClaim{"codex", "machine", "-archived-thread"}}},
		{"retained location cannot advertise approval", `{"worker_id":"worker","revision":3,"kind":"codex","host":"machine","target":"-archived-thread","host_wake":true}`, false, WakeLocation{}},
		{"incomplete Codex", `{"worker_id":"worker","revision":3,"kind":"codex","host":"machine"}`, false, WakeLocation{}},
		{"no revision", `{"worker_id":"worker"}`, false, WakeLocation{}},
		{"unexpected", `{"worker_id":"worker","revision":3,"unknown":true}`, false, WakeLocation{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var got WakeLocation
			err := decodeWakeLocation([]byte(tc.body), &got)
			if (err == nil) != tc.ok || got != tc.want {
				t.Fatalf("decode = %+v, %v; want %+v (ok=%t)", got, err, tc.want, tc.ok)
			}
		})
	}
	request, err := json.Marshal(WakeLocationClaim{"codex", "machine", "chat"})
	if err != nil || string(request) != `{"kind":"codex","host":"machine","target":"chat"}` {
		t.Fatalf("claim request wire = %s, %v", request, err)
	}
}

func TestDecodeHostWakeAttentionWire(t *testing.T) {
	var got HostWakeAttentionPage
	if err := decodeHostWakeAttention([]byte(`{"items":[{"worker_id":"worker","kind":"codex","target":"chat","claim_generation":2,"sequence":3,"event_type":"job.ready"}],"next_cursor":"cursor","has_more":false}`), &got); err != nil {
		t.Fatal(err)
	}
	want := HostWakeAttentionItem{HostWakeClaim: HostWakeClaim{"worker", "codex", "chat", 2}, Sequence: 3, EventType: "job.ready"}
	if len(got.Items) != 1 || got.Items[0] != want || got.NextCursor != "cursor" || got.HasMore {
		t.Fatalf("decoded page = %+v", got)
	}
	if err := decodeHostWakeAttention([]byte(`{"items":[],"next_cursor":"cursor","has_more":false}`), &got); err != nil || got.Items == nil || len(got.Items) != 0 {
		t.Fatalf("empty page = %+v, %v", got, err)
	}
	if err := decodeHostWakeAttention([]byte(`{"items":[{"worker_id":"worker","kind":"codex","target":"chat","sequence":3,"event_type":"job.ready"}],"next_cursor":"cursor","has_more":false}`), &got); err == nil {
		t.Fatal("accepted missing claim generation")
	}
}

func TestHostWakeStreamErrorKeepsHostRecoveryAndTransportStatus(t *testing.T) {
	c := &Client{token: "inert-local-fixture-token"}
	resync := []byte(`{"error":{"code":"resync_required","message":"Get a scoped snapshot."},"request_id":"request-one"}`)
	for _, status := range []int{0, 409} {
		got := c.hostWakeStreamError(resync, status)
		if got.Status != 409 || got.Code != "resync_required" ||
			got.Action != "Call HostWakeHead for the same host, then resume the host wake stream from its cursor." {
			t.Fatalf("status %d: %#v", status, got)
		}
	}
	for _, status := range []int{401, 403, 404, 502, 503, 504} {
		got := c.hostWakeStreamError(nil, status)
		if got.Status != status || got.Code != "invalid_response" {
			t.Fatalf("status %d without a service envelope: %#v", status, got)
		}
	}
}
