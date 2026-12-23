package client

import (
	"github.com/FireController-FireDevOps/FireController/internal/coordimportmodel"
	"testing"
)

func TestPreparedMessageRetainedTimePrecision(t *testing.T) {
	m := coordimportmodel.PreparedMessage{SourceKey: "key", SenderWorkerID: "sender", RecipientWorkerID: "recipient", Body: "body", CreatedAt: "0001-01-01T00:00:00.0000000001Z", SeenAt: "0001-01-01T00:00:00.0000000002Z", AcknowledgedAt: "0001-01-01T00:00:00.0000000003Z"}
	if !validPreparedMessages([]coordimportmodel.PreparedMessage{m}) {
		t.Fatal("valid retained subnanosecond rejected")
	}
	m.AcknowledgedAt = "0001-01-01T00:00:00.0000000001Z"
	if validPreparedMessages([]coordimportmodel.PreparedMessage{m}) {
		t.Fatal("reversed full fraction accepted")
	}
}
