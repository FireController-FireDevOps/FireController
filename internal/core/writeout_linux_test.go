package core

import "testing"

func TestWriteOutChunksStopsAtChunkBoundary(t *testing.T) {
	done := make(chan struct{})
	calls := 0
	sent, keepGoing := writeOutChunks(done, 0, 10*writeOutStep, func(offset, length int64) error {
		calls++
		if calls != 1 || offset != 0 || length != writeOutStep {
			t.Fatalf("unexpected flush after stop: call %d offset %d length %d", calls, offset, length)
		}
		close(done)
		return nil
	})
	if calls != 1 || sent != writeOutStep || keepGoing {
		t.Fatalf("stopped flush: calls=%d sent=%d keepGoing=%t", calls, sent, keepGoing)
	}

	sent, keepGoing = writeOutChunks(done, sent, 10*writeOutStep, func(offset, length int64) error {
		t.Fatal("flush called after stop")
		return nil
	})
	if sent != writeOutStep || keepGoing {
		t.Fatalf("already stopped flush: sent=%d keepGoing=%t", sent, keepGoing)
	}
}

func TestWriteOutChunksLeavesUnfinishedTail(t *testing.T) {
	done := make(chan struct{})
	var flushed int64
	sent, keepGoing := writeOutChunks(done, 0, 4*writeOutStep+1, func(offset, length int64) error {
		if offset != flushed || length != writeOutStep {
			t.Fatalf("unexpected flush: offset=%d length=%d", offset, length)
		}
		flushed += length
		return nil
	})
	if sent != 3*writeOutStep || flushed != sent || !keepGoing {
		t.Fatalf("complete flush: sent=%d flushed=%d keepGoing=%t", sent, flushed, keepGoing)
	}
}
