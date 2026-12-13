package reviewexec

import (
	"encoding/json"
	"net/http"
	"testing"
)

func TestExecutionQueueUnchangedKeepsMatchingDeliverySnapshot(t *testing.T) {
	f := newAttemptFixture(t)
	engine, err := New(f.store, attemptCapabilities, WithExecutionQueuePublication())
	if err != nil {
		t.Fatal(err)
	}
	f.e = engine
	mux := http.NewServeMux()
	engine.Register(mux)
	f.handler = mux
	base := "/api/v1/projects/" + attemptProject + "/reviews/execution"
	revision := int64(0)
	config := Configuration{ExpectedRevision: &revision, CapabilityID: "test-capability", Mode: "stacked", Queue: []int64{2, 4}, Channels: []string{"cli"}}
	if got := f.request("POST", base+"/configuration", f.admin, "initial", encoded(config)); got.Code != http.StatusCreated {
		t.Fatalf("configure: %d %s", got.Code, got.Body.String())
	}
	snapshot := func() string {
		t.Helper()
		var id string
		if err := f.store.DB().QueryRow("SELECT snapshot_id FROM review_workspace WHERE project_id=?", attemptProject).Scan(&id); err != nil || id == "" {
			t.Fatalf("Delivery head unavailable: %q %v", id, err)
		}
		return id
	}
	before := snapshot()
	move := QueueChange{ExpectedConfigurationRevision: 1, PullNumber: 4, Position: "last"}
	request := func() string {
		t.Helper()
		got := f.request("POST", base+"/queue/move", f.writer, "move-already-last", encoded(move))
		var receipt Receipt
		if err := json.Unmarshal(got.Body.Bytes(), &receipt); err != nil || got.Code != http.StatusCreated || receipt.State != "unchanged" || receipt.Revision != 1 {
			t.Fatalf("matching Delivery order did not return unchanged: %d %s %v", got.Code, got.Body.String(), err)
		}
		return got.Body.String()
	}
	if got := request(); request() != got {
		t.Fatal("exact no-op replay changed the receipt")
	}
	if snapshot() != before {
		t.Fatal("no-op move wrote another Delivery snapshot")
	}
}
