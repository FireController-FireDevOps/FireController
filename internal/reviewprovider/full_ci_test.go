package reviewprovider

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
)

// GitHub reports both runs as successful pull_request runs. Only the
// earlier one posted the configured pending status.
func TestRerunFullCIRequiresStatusProducerAndCurrentComparison(t *testing.T) {
	const link = "https://github.com/owner/repo/actions/runs/11"
	const when = "2026-01-01T10:01:00Z"
	for _, tt := range []struct {
		name                   string
		target                 string
		wantStart, wantMissing bool
		reads                  int32
	}{
		{"ordinary", link, true, false, 2},
		{"exact attempt", link + "/attempts/1", true, false, 2},
		{"old attempt", link + "/attempts/1", false, true, 1},
		{"wrong workflow", link, false, true, 1},
		{"event base changed", link, false, true, 2},
		{"current association only", link, false, true, 2},
		{"linked test merge", link, true, false, 2},
		{"unlinked test merge", "", false, true, 2},
		{"old test merge", link, false, true, 2},
		{"merge not computed", link, false, true, 2},
		{"merge conflicting", link, false, true, 2},
		{"merge missing", link, false, true, 2},
		{"conflicting evidence", link, false, true, 2},
		{"newer edit", link, true, false, 2},
		{"only edit", link, false, true, 1},
		{"only edit without link", "", false, true, 1},
		{"unlinked pending", "", true, false, 2},
		{"overlap", "", false, true, 1},
		{"rerun spans edit", "", false, true, 1},
		{"link settles overlap", link, true, false, 2},
		{"linked wrong head", link, false, true, 2},
		{"linked wrong base", link, false, true, 2},
		{"incomplete history", "", false, true, 1},
		{"old parent", link, false, true, 2},
		{"base moves during list", "", false, true, 2},
		{"head moves during list", "", false, true, 2},
		{"closed during list", "", false, true, 2},
		{"still running", link, false, false, 2},
		{"wrong project", "https://github.com/other/repo/actions/runs/11", false, true, 0},
	} {
		t.Run(tt.name, func(t *testing.T) {
			run := func(id int, start, end string) map[string]any {
				return map[string]any{
					"id": id, "run_number": id, "run_attempt": 1, "path": ".github/workflows/build.yml",
					"head_sha": candidateHead, "event": "pull_request", "status": "completed", "conclusion": "success",
					"created_at": start, "updated_at": end,
					"pull_requests": []any{map[string]any{"number": 7, "base": map[string]any{"sha": candidateBase, "ref": "main"}}}}
			}
			original := run(11, "2026-01-01T10:00:00Z", "2026-01-01T10:02:00Z")
			original["display_title"] = "Build base-" + candidateBase
			description := ""
			edit := run(13, "2026-01-01T10:03:00Z", "2026-01-01T10:04:00Z")
			runs := []any{edit, original}
			pull := candidatePullFixture()
			switch tt.name {
			case "ordinary":
				runs = runs[1:]
			case "exact attempt":
				original["display_title"] = "CI — Validation pr-7 base-" + candidateBase + " head-" + candidateHead
			case "old attempt":
				original["run_attempt"] = 2
			case "wrong workflow":
				original["path"] = ".github/workflows/another.yml"
			case "event base changed":
				original["display_title"] = "check base-" + candidateMerge + " head-" + candidateHead
			case "current association only":
				original["display_title"] = "Build"
			case "linked test merge", "unlinked test merge", "old test merge", "merge not computed", "merge conflicting", "merge missing", "conflicting evidence":
				original["display_title"] = "Build"
				description = "Quick checks only on merge " + candidateMerge + " (#7 into main)"
				switch tt.name {
				case "old test merge":
					pull["merge_commit_sha"] = "dddddddddddddddddddddddddddddddddddddddd"
				case "merge not computed":
					pull["mergeable"] = nil
				case "merge conflicting":
					pull["mergeable"] = false
				case "merge missing":
					pull["merge_commit_sha"] = nil
				case "conflicting evidence":
					original["display_title"] = "Build base-" + candidateHead
				}
			case "only edit", "only edit without link":
				runs = runs[:1]
			case "overlap":
				edit["created_at"] = when
			case "rerun spans edit", "link settles overlap":
				// A second attempt extends the original interval across the edit.
				original["run_attempt"] = 2
				original["updated_at"] = "2026-01-01T10:10:00Z"
			case "linked wrong head":
				original["head_sha"] = candidateMerge
			case "linked wrong base":
				original["pull_requests"] = []any{map[string]any{"number": 7, "base": map[string]any{"sha": candidateMerge, "ref": "main"}}}
			case "still running":
				original["status"] = "in_progress"
			case "old parent":
				pull["base"].(map[string]any)["ref"] = "another-parent"
			}
			var reads, posts atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.Method + " " + r.URL.Path {
				case "GET /repos/owner/repo/actions/runs/11":
					reads.Add(1)
					if tt.target == "" {
						t.Error("looked up an unlinked run")
					}
					if tt.name == "only edit" {
						http.NotFound(w, r)
						return
					}
					_ = json.NewEncoder(w).Encode(original)
				case "GET /repos/owner/repo/actions/workflows/build.yml/runs":
					reads.Add(1)
					if tt.target != "" || r.URL.Query().Get("head_sha") != candidateHead || r.URL.Query().Get("event") != "pull_request" {
						t.Error("unexpected workflow listing")
					}
					total := len(runs)
					if tt.name == "incomplete history" {
						total++
					}
					_ = json.NewEncoder(w).Encode(map[string]any{"total_count": total, "workflow_runs": runs})
				case "GET " + candidatePullPath:
					if reads.Add(1) != 2 {
						t.Error("PR must be checked after reading runs")
					}
					switch tt.name {
					case "base moves during list":
						pull["base"].(map[string]any)["sha"] = candidateMerge
					case "head moves during list":
						pull["head"].(map[string]any)["sha"] = candidateMerge
					case "closed during list":
						pull["state"] = "closed"
					}
					_ = json.NewEncoder(w).Encode(pull)
				case "POST /repos/owner/repo/actions/runs/11/rerun":
					posts.Add(1)
					w.WriteHeader(http.StatusCreated)
				default:
					t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
					w.WriteHeader(http.StatusNotFound)
				}
			}))
			defer server.Close()
			status := CommitStatus{State: "pending", CreatedAt: when, Description: description}
			if tt.name == "rerun spans edit" || tt.name == "link settles overlap" {
				status.CreatedAt = "2026-01-01T10:03:30Z"
			}
			if tt.target != "" {
				status.TargetURL = &tt.target
			}
			started, err := testGitHub(server, "synthetic-secret").RerunFullCI(t.Context(), "owner/repo", "build.yml", 7, candidateHead, status)
			var wantErr error
			if tt.wantMissing {
				wantErr = ErrNoFullCIRun
			}
			var wantPosts int32
			if tt.wantStart {
				wantPosts = 1
			}
			if !errors.Is(err, wantErr) || started != tt.wantStart || posts.Load() != wantPosts || reads.Load() != tt.reads {
				t.Fatalf("started=%v err=%v reads=%d reruns=%d", started, err, reads.Load(), posts.Load())
			}
		})
	}
}
