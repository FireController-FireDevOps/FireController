package reviewprovider

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// GitHub's own FireMUD jobs of 23 Dec 2026, one run each, as the live service
// saves them: every way a job can end, with and without a machine.
func TestReadSavedRepliesUsesGitHubsOwnJobs(t *testing.T) {
	data, err := os.ReadFile("testdata/github-actions-jobs-2026-12-23.json")
	if err != nil {
		t.Fatal(err)
	}
	var recorded struct {
		Jobs []map[string]any `json:"jobs"`
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	if err := decoder.Decode(&recorded); err != nil || len(recorded.Jobs) != 5 {
		t.Fatalf("%v, %d jobs", err, len(recorded.Jobs))
	}
	save := func(change func(map[string]any)) string {
		g, err := NewGitHub("synthetic-token")
		if err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(t.TempDir(), "saved.gob")
		g.LoadConditional(path)
		for _, job := range recorded.Jobs {
			change(job)
			body, err := json.Marshal(map[string]any{"total_count": 1, "jobs": []any{job}})
			if err != nil {
				t.Fatal(err)
			}
			g.RememberReply("/repos/benhook1013/FireMUD/actions/runs/"+job["run_id"].(json.Number).String()+"/attempts/"+job["run_attempt"].(json.Number).String()+"/jobs?page=1&per_page=100", string(body))
		}
		if err := g.SaveConditional(); err != nil {
			t.Fatal(err)
		}
		return path
	}
	read := func(path string) SavedReplies {
		kinds, err := ReadSavedReplies(context.Background(), path)
		if err != nil || len(kinds) != 1 || kinds[0].Kind != "actions_jobs" {
			t.Fatalf("%v, %+v", err, kinds)
		}
		return kinds[0]
	}
	good := read(save(func(map[string]any) {}))
	if good.Read == 0 || good.Refused != 0 {
		t.Fatalf("real replies: %+v", good)
	}
	bad := read(save(func(job map[string]any) { job["runner_id"] = "none" }))
	if bad.Refused != good.Read || bad.Read != 0 || !strings.Contains(bad.First, "/jobs") {
		t.Fatalf("unreadable replies: %+v", bad)
	}
}
