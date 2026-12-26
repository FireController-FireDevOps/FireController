package mcpadapter

import (
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/core"
	"github.com/FireController-FireDevOps/FireController/internal/inbox"
)

func TestSuppressedAttentionPageAdvancesBeforeWaiting(t *testing.T) {
	type page struct {
		inspected int
		head      int64
		peer      string
	}
	var cursor int64
	var reads, rereads int
	read := func() page {
		reads++
		switch cursor {
		case 0:
			return page{inspected: eventPageLimit, head: eventPageLimit}
		case eventPageLimit:
			return page{inspected: 1, head: eventPageLimit + 1, peer: "ordinary-peer-message"}
		default:
			t.Fatalf("unexpected inspected cursor %d", cursor)
			return page{}
		}
	}

	first := read()
	if first.peer != "" {
		t.Fatal("first page of suppressed attention unexpectedly contains a peer")
	}
	advanceSuppressedAttentionPage(&rereads, first.inspected, cursor, first.head, func(head int64) error {
		cursor = head
		return nil
	}, func() {
		t.Fatal("idle wait before inspecting the next page of attention")
	})
	second := read()
	if reads != 2 || rereads != 1 || second.peer != "ordinary-peer-message" || second.head != eventPageLimit+1 {
		t.Fatalf("first advancing cursor did not uncover the peer: reads=%d rereads=%d page=%+v", reads, rereads, second)
	}
}

func TestSuppressedAttentionPageRespectsScanBudgetAndProgress(t *testing.T) {
	var cursor int64
	var rereads, waits, advances int
	advance := func(head int64) error {
		advances++
		cursor = head
		return nil
	}
	wait := func() { waits++ }
	for i := 0; i <= eventSuppressedMaxRereads; i++ {
		advanceSuppressedAttentionPage(&rereads, eventPageLimit, cursor, cursor+eventPageLimit, advance, wait)
	}
	if waits != 1 || rereads != 0 || advances != eventSuppressedMaxRereads+1 {
		t.Fatalf("budget did not return to idle: waits=%d rereads=%d advances=%d", waits, rereads, advances)
	}
	advanceSuppressedAttentionPage(&rereads, eventPageLimit, cursor, cursor, advance, wait)
	if waits != 2 || rereads != 0 || advances != eventSuppressedMaxRereads+1 {
		t.Fatalf("no-progress scan did not wait without another cursor write: waits=%d rereads=%d advances=%d", waits, rereads, advances)
	}
	advanceSuppressedAttentionPage(&rereads, 1, cursor, cursor+1, advance, wait)
	if waits != 3 || rereads != 0 || advances != eventSuppressedMaxRereads+2 {
		t.Fatalf("short scan did not persist and wait: waits=%d rereads=%d advances=%d", waits, rereads, advances)
	}
}

func TestSuppressedAttentionPageWaitsWhenCursorWriteFails(t *testing.T) {
	cursor := int64(100)
	rereads, waits, attempts := 2, 0, 0
	advanceSuppressedAttentionPage(&rereads, eventPageLimit, cursor, cursor+eventPageLimit, func(head int64) error {
		attempts++
		if head != 200 {
			t.Fatalf("unexpected cursor target %d", head)
		}
		return errors.New("synthetic cursor write failure")
	}, func() {
		waits++
		if rereads != 0 || cursor != 100 {
			t.Fatalf("waiting without resetting immediate reads or after unexpected cursor movement: %d, %d", rereads, cursor)
		}
	})
	if attempts != 1 || waits != 1 {
		t.Fatalf("failed save retried immediately or skipped waiting: attempts=%d waits=%d", attempts, waits)
	}
}

func TestAttentionPayloadPreservesFullPageHintWithoutInflatingCounts(t *testing.T) {
	inspected := make([]core.ConnectorAttention, eventPageLimit)
	for i := range inspected {
		inspected[i] = core.ConnectorAttention{Kind: "message", Sender: "worker"}
	}
	inspected[0] = core.ConnectorAttention{Kind: "message", Sender: "peer", ID: "message_one"}
	inspected[1] = core.ConnectorAttention{Kind: "job", Sender: "peer", ID: "job_one"}
	for _, count := range []int{eventPageLimit, eventPageLimit - 1} {
		page := representedAttentionPage(inspected[:count], "worker")
		payload := attentionPagePayload("project", "project_exact", "worker", page, inbox.WakeSummary{}, time.Now)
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

func TestAttentionPayloadCountsReadinessUpdatesBeyondUniqueIDSample(t *testing.T) {
	inspected := []core.ConnectorAttention{
		{Kind: "job", Sender: "peer", ID: "first"},
		{Kind: "job", Sender: "peer", ID: "first"},
		{Kind: "job", Sender: "worker", ID: "self"},
	}
	wantIDs := []string{"first"}
	for i := 1; i <= eventIDsInPayload; i++ {
		id := fmt.Sprintf("job_%d", i)
		inspected = append(inspected, core.ConnectorAttention{Kind: "job", Sender: "peer", ID: id})
		if i < eventIDsInPayload {
			wantIDs = append(wantIDs, id)
		}
	}
	now := func() time.Time { return time.Unix(1, 0).UTC() }
	page := representedAttentionPage(inspected, "worker")
	payload := attentionPagePayload("project", "project_exact", "worker", page, inbox.WakeSummary{}, now)
	if got := payload["jobs_ready"]; got != eventIDsInPayload+2 {
		t.Fatalf("readiness update count = %v, want %d", got, eventIDsInPayload+2)
	}
	if got := payload["job_ids"]; !reflect.DeepEqual(got, wantIDs) {
		t.Fatalf("readiness ID sample = %v, want %v", got, wantIDs)
	}
	if got := payload["summary"].(string); strings.Contains(got, "More activity may be pending.") {
		t.Fatalf("bounded ID sample alone must not imply a full storage page: %q", got)
	}
}
