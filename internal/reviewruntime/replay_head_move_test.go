package reviewruntime

import (
	"encoding/json"
	"os"
	"reflect"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

// After a push, CodeRabbit replaces its summary with a "Review skipped" notice
// for the new head and GitHub moves inline comments to it. A finished review
// that is still unread (FireMUD #3597) must import the same from that state.
func TestRecordedReviewImportsAfterHeadMoves(t *testing.T) {
	raw, err := os.ReadFile("testdata/replay/untitled-item-two-sources.json")
	if err != nil {
		t.Fatal(err)
	}
	var recording replayRecording
	if err := json.Unmarshal(raw, &recording); err != nil {
		t.Fatal(err)
	}
	moved := recording.Comments[recording.Frames[0].Comments[0]]
	if !strings.Contains(moved.Body, "## Review skipped") || !strings.Contains(moved.Body, "{{head}}") {
		t.Fatal("the recording no longer starts from a push notice")
	}
	newHead := strings.Repeat("9", 40)
	moved.Body = strings.NewReplacer("{{head}}", newHead, "{{head:7}}", newHead[:7]).Replace(moved.Body)
	last := &recording.Frames[len(recording.Frames)-1]
	moved.UpdatedAt = last.At.Add(-10 * time.Second).Truncate(time.Second)
	recording.Comments = append(recording.Comments, moved)
	for i, c := range last.Comments {
		if recording.Comments[c].ID == moved.ID {
			last.Comments[i] = len(recording.Comments) - 1
		}
	}
	changed, err := json.Marshal(recording)
	if err != nil {
		t.Fatal(err)
	}
	synctest.Test(t, func(t *testing.T) {
		if got := runRecording(t, changed); !reflect.DeepEqual(got.Findings, recording.Expect.Findings) || !strings.HasPrefix(got.Course[len(got.Course)-1], "completed ") {
			t.Fatalf("the moved head changed the import: %+v", got)
		}
	})
}
