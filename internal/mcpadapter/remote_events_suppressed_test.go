package mcpadapter

import "testing"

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
