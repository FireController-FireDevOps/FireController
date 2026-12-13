package reviewexec

import (
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"testing"
)

func TestAutomaticDependenciesRetainsLongValidatedStack(t *testing.T) {
	const (
		n       = 102
		channel = "cli"
		project = "stack"
		at      = "2026-11-20T19:00:00Z"
	)
	var revision int64
	c := Configuration{ExpectedRevision: &revision, CapabilityID: "test", Mode: "stacked", Channels: []string{channel}}
	frame := frontFrame{repository: 1, configuration: 1, checkedAt: at, observedAt: at, complete: true}
	for number := int64(1); number <= n; number++ {
		head, base := fmt.Sprintf("%040x", number), fmt.Sprintf("%040x", number-1)
		c.Queue = append(c.Queue, number)
		frame.prefix = append(frame.prefix, frontPull{
			Number: number, VisibleAtAcquisition: true, State: "open", HeadSHA: head,
			BaseSHA: base, BaseRef: "main", ParentPullNumber: number - 1, ParentSHA: base, ObservedAt: at,
		})
	}
	body, err := json.Marshal(frame.prefix)
	if err != nil || len(body) > maxFrontPrefixBytes || !validFrontFrame(frame, c, channel) {
		t.Fatalf("normal 102-PR frame is not admissible (bytes=%d, marshal=%v)", len(body), err)
	}
	ctx := context.WithValue(t.Context(), automaticFrameKey{}, automaticFrameSnapshot{
		project: project, channel: channel, byNumber: indexAutomaticDependencyFrame(frame), found: true,
	})
	got, err := automaticDependenciesChannel(ctx, nil, project, n, channel)
	if err != nil || len(got) != n-1 {
		t.Fatalf("retained dependencies = %d, want %d; error %v", len(got), n-1, err)
	}
	for i, gotRow := range got {
		ancestor := frame.prefix[n-i-2]
		want := []any{ancestor.Number, ancestor.HeadSHA, ancestor.ParentPullNumber, ancestor.ParentSHA}
		if !reflect.DeepEqual(gotRow, want) {
			t.Fatalf("dependency %d = %v, want %v", i, gotRow, want)
		}
	}
}
