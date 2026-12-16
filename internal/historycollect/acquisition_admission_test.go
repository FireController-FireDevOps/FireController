package historycollect

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

func TestCaptureAcquisitionBudgetSeparatesWorkerLifetime(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		active := t.Context()
		read, cancel := context.WithTimeout(active, 15*time.Second)
		defer cancel()
		time.Sleep(14 * time.Second)
		if err := captureAcquisitionError(read, nil); err != nil {
			t.Fatalf("in-budget capture: %v", err)
		}
		time.Sleep(time.Second)
		if err := captureAcquisitionError(read, nil); !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("successful result at deadline: %v", err)
		}
		if active.Err() != nil {
			t.Fatalf("acquisition deadline canceled worker lifetime: %v", active.Err())
		}
	})
}

func TestEncodeCollectionCaptureAdmission(t *testing.T) {
	c := Capture{Facts: json.RawMessage(`[]`)}
	b, err := encodeCollectionCapture(c)
	if err != nil {
		t.Fatal(err)
	}
	// Use a harmless JSON string to vary the actual encoded body by one byte.
	c.Facts = json.RawMessage(`"` + strings.Repeat("a", maxCaptureBytes-len(b)) + `"`)
	b, err = encodeCollectionCapture(c)
	if err != nil || len(b) != maxCaptureBytes {
		t.Fatalf("exact limit: %d bytes, %v", len(b), err)
	}
	for name, facts := range map[string]json.RawMessage{
		"over-limit":   append(append(json.RawMessage(nil), c.Facts[:len(c.Facts)-1]...), 'a', '"'),
		"bad-encoding": json.RawMessage(`[`),
	} {
		t.Run(name, func(t *testing.T) {
			c.Facts = facts
			b, err := encodeCollectionCapture(c)
			if b != nil || err == nil || collectionReason(err) != "source_invalid" {
				t.Fatalf("refusal returned %d bytes, err %v", len(b), err)
			}
		})
	}
}
