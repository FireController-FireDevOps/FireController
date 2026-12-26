package jobs_test

import (
	"reflect"
	"strconv"
	"strings"
	"testing"

	"github.com/FireController-FireDevOps/FireController/internal/jobs"
)

func preparedJobSnapshot() jobs.PreparedJob {
	return jobs.PreparedJob{
		SourceKey: " original source key ", SourceRevision: 42,
		Title: "Historical job 雪", Brief: "  Original brief\n\twith space  ", Status: "parked",
		CreatedAt: "2024-02-03T04:05:06.123456789+13:00", UpdatedAt: "2024-03-04T05:06:07Z",
		Checkpoints: []jobs.PreparedCheckpoint{
			{SourceKey: "checkpoint one", ActorID: "original-actor", Done: "  Original done 雪  ", Next: "next\nstep",
				Blocker: "  blocker  ", Evidence: []string{"ref-two", "ref-one"}, CreatedAt: "2024-03-04T05:06:07+13:00"},
			{SourceKey: "checkpoint two", ActorID: "another-actor", Done: "second", Next: "continue", CreatedAt: "2024-02-04T05:06:07Z"},
		},
	}
}

func TestPreparedJobNormalizationPreservesHistoricalBytes(t *testing.T) {
	original := preparedJobSnapshot()
	normalized, err := jobs.NormalizePreparedJob(original)
	if err != nil {
		t.Fatal(err)
	}
	want := preparedJobSnapshot()
	want.Checkpoints[1].Evidence = []string{}
	if !reflect.DeepEqual(normalized, want) {
		t.Fatal("normalization rewrote historical content")
	}
	normalized.Checkpoints[0].Evidence[0] = "changed"
	if original.Checkpoints[0].Evidence[0] != "ref-two" || original.Checkpoints[1].Evidence != nil {
		t.Fatal("normalization mutated caller-owned collections")
	}
	original.Checkpoints = nil
	value, err := jobs.NormalizePreparedJob(original)
	if err != nil || value.Checkpoints == nil || len(value.Checkpoints) != 0 {
		t.Fatal("absent checkpoints were not normalized to an empty collection")
	}
	// Native byte limits, not rune counts, govern admission.
	original.SourceKey = strings.Repeat("k", 200)
	original.Title = strings.Repeat("t", 240)
	original.Brief = strings.Repeat("b", 32768)
	if _, err := jobs.NormalizePreparedJob(original); err != nil {
		t.Fatal("exact native byte bounds refused:", err)
	}
	original.Checkpoints = make([]jobs.PreparedCheckpoint, 100)
	for i := range original.Checkpoints {
		original.Checkpoints[i] = jobs.PreparedCheckpoint{SourceKey: strconv.Itoa(i), ActorID: "historical-actor", Done: "done", Next: "next", CreatedAt: original.UpdatedAt}
	}
	if value, err := jobs.NormalizePreparedJob(original); err != nil || len(value.Checkpoints) != 100 {
		t.Fatal("exact checkpoint count refused:", err)
	}
}

func TestPreparedJobNormalizationRefusesInvalidSnapshots(t *testing.T) {
	tests := map[string]func(*jobs.PreparedJob){
		"blank source":      func(v *jobs.PreparedJob) { v.SourceKey = " \t\n" },
		"source bytes":      func(v *jobs.PreparedJob) { v.SourceKey = strings.Repeat("雪", 67) },
		"source utf8":       func(v *jobs.PreparedJob) { v.SourceKey = string([]byte{255}) },
		"source revision":   func(v *jobs.PreparedJob) { v.SourceRevision = 0 },
		"padded title":      func(v *jobs.PreparedJob) { v.Title = " padded " },
		"empty title":       func(v *jobs.PreparedJob) { v.Title = "" },
		"title utf8":        func(v *jobs.PreparedJob) { v.Title = string([]byte{255}) },
		"title bytes":       func(v *jobs.PreparedJob) { v.Title = strings.Repeat("雪", 81) },
		"brief utf8":        func(v *jobs.PreparedJob) { v.Brief = string([]byte{255}) },
		"brief bytes":       func(v *jobs.PreparedJob) { v.Brief = strings.Repeat("雪", 10923) },
		"status":            func(v *jobs.PreparedJob) { v.Status = "unknown" },
		"job worker":        func(v *jobs.PreparedJob) { v.WorkerID = "../worker" },
		"zero created":      func(v *jobs.PreparedJob) { v.CreatedAt = "0001-01-01T00:00:00Z" },
		"missing updated":   func(v *jobs.PreparedJob) { v.UpdatedAt = "" },
		"invalid updated":   func(v *jobs.PreparedJob) { v.UpdatedAt = "yesterday" },
		"long time":         func(v *jobs.PreparedJob) { v.CreatedAt = "2024-02-03T04:05:06." + strings.Repeat("1", 64) + "Z" },
		"checkpoint source": func(v *jobs.PreparedJob) { v.Checkpoints[0].SourceKey = " " },
		"duplicate source":  func(v *jobs.PreparedJob) { v.Checkpoints[1].SourceKey = v.Checkpoints[0].SourceKey },
		"actor":             func(v *jobs.PreparedJob) { v.Checkpoints[0].ActorID = "" },
		"checkpoint worker": func(v *jobs.PreparedJob) { v.Checkpoints[0].WorkerID = "bad worker" },
		"checkpoint time":   func(v *jobs.PreparedJob) { v.Checkpoints[0].CreatedAt = "" },
		"blank done":        func(v *jobs.PreparedJob) { v.Checkpoints[0].Done = "\t" },
		"control next":      func(v *jobs.PreparedJob) { v.Checkpoints[0].Next = "next\x00" },
		"blocker bytes":     func(v *jobs.PreparedJob) { v.Checkpoints[0].Blocker = strings.Repeat("b", 4097) },
		"blank evidence":    func(v *jobs.PreparedJob) { v.Checkpoints[0].Evidence = []string{" "} },
		"checkpoint count":  func(v *jobs.PreparedJob) { v.Checkpoints = make([]jobs.PreparedCheckpoint, 101) },
	}
	for name, mutate := range tests {
		t.Run(name, func(t *testing.T) {
			value := preparedJobSnapshot()
			mutate(&value)
			if _, err := jobs.NormalizePreparedJob(value); err == nil {
				t.Fatal("invalid snapshot admitted")
			}
		})
	}
}
