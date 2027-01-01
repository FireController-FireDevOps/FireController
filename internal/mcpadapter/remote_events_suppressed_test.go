package mcpadapter

import (
	"reflect"
	"strings"
	"testing"

	"github.com/FireController-FireDevOps/FireController/internal/core"
)

func TestAttentionPayloadPreservesFullPageHintWithoutInflatingCounts(t *testing.T) {
	d := eventDispatcher{store: openLocalEventTestStore(t)}
	inspected := make([]core.ConnectorAttention, eventPageLimit)
	for i := range inspected {
		inspected[i] = core.ConnectorAttention{Kind: "message", Sender: "worker"}
	}
	inspected[0] = core.ConnectorAttention{Kind: "message", Sender: "peer", ID: "message_one"}
	inspected[1] = core.ConnectorAttention{Kind: "job", Sender: "peer", ID: "job_one"}
	for _, count := range []int{eventPageLimit, eventPageLimit - 1} {
		pending, full := pendingEventPage(inspected[:count], "worker")
		payload := d.attentionPayload(t.Context(), core.ConnectorEventSubscription{ProjectID: "project_exact", WorkerID: "worker"}, pending, full)
		if payload["messages"] != 1 || payload["jobs_ready"] != 1 ||
			!reflect.DeepEqual(payload["message_ids"], []string{"message_one"}) ||
			!reflect.DeepEqual(payload["job_ids"], []string{"job_one"}) {
			t.Fatalf("suppressed items changed represented counts or IDs: %+v", payload)
		}
		summary := payload["summary"].(string)
		if strings.Contains(summary, "More activity may be pending.") != (count == eventPageLimit) {
			t.Fatalf("inspected page length %d yielded the wrong remaining-activity hint: %q", count, summary)
		}
	}
}
