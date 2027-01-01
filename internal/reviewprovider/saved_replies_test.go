package reviewprovider

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// One reply for each way a job can end, with and without a machine, as the
// live service saves them.
func TestReadSavedRepliesReadsEveryJobShape(t *testing.T) {
	data, err := os.ReadFile("testdata/github-actions-jobs.json")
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
		for i, job := range recorded.Jobs {
			// Two jobs share a run; each needs a run of its own here.
			job["run_id"], job["run_attempt"] = i+1, 1
			change(job)
			body, err := json.Marshal(map[string]any{"total_count": 1, "jobs": []any{job}})
			if err != nil {
				t.Fatal(err)
			}
			g.RememberReply(fmt.Sprintf("/repos/owner/repo/actions/runs/%d/attempts/1/jobs?page=1&per_page=100", i+1), string(body))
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
	if good.Read != len(recorded.Jobs) || good.Refused != 0 {
		t.Fatalf("real replies: %+v", good)
	}
	bad := read(save(func(job map[string]any) { job["runner_id"] = "none" }))
	if bad.Refused != good.Read || bad.Read != 0 || !strings.Contains(bad.First, "/jobs") {
		t.Fatalf("unreadable replies: %+v", bad)
	}
}

func TestReadSavedRepliesJudgesRunLists(t *testing.T) {
	head := strings.Repeat("a", 40)
	for body, readable := range map[string]bool{
		`{"total_count":0,"workflow_runs":[]}`:              true,
		`{"total_count":1,"workflow_runs":{}}`:              false,
		`{"total_count":1,"workflow_runs":[{"id":"none"}]}`: false,
		`{}`: false,
	} {
		g, err := NewGitHub("synthetic-token")
		if err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(t.TempDir(), "saved.gob")
		g.LoadConditional(path)
		g.RememberReply("/repos/owner/repo/actions/runs?head_sha="+head+"&page=1&per_page=100", body)
		if err := g.SaveConditional(); err != nil {
			t.Fatal(err)
		}
		kinds, err := ReadSavedReplies(t.Context(), path)
		if err != nil || len(kinds) != 1 || kinds[0].Kind != "actions_runs" || (kinds[0].Read == 1) != readable || (kinds[0].Refused == 1) == readable {
			t.Errorf("%s: %+v, %v", body, kinds, err)
		}
	}
}

// The App behind a status is looked up on top; its missing reply must not hide
// that the statuses were read.
func TestReadSavedRepliesReadsStatusesWithoutTheirApp(t *testing.T) {
	g, err := NewGitHub("synthetic-token")
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "saved.gob")
	g.LoadConditional(path)
	status := ciStatusFixture(1)
	status["creator"] = map[string]any{"login": "fixture-app[bot]", "type": "Bot"}
	g.RememberReply("/repos/owner/repo/commits/"+ciHead+"/statuses?page=1&per_page=100", ciJSON([]map[string]any{status}))
	if err := g.SaveConditional(); err != nil {
		t.Fatal(err)
	}
	kinds, err := ReadSavedReplies(t.Context(), path)
	if err != nil || len(kinds) != 1 || kinds[0].Kind != "statuses" || kinds[0].Read != 1 {
		t.Fatalf("%+v, %v", kinds, err)
	}
}

func TestSavedReplyRefusesMalformedFirstPageWithNextLink(t *testing.T) {
	g, err := NewGitHub("synthetic-token")
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "saved.gob")
	g.LoadConditional(path)
	url := githubAPIURL + "/repos/owner/repo/actions/runs?head_sha=" + strings.Repeat("a", 40) + "&page=1&per_page=100"
	req, err := http.NewRequest(http.MethodGet, url, nil)
	if err != nil {
		t.Fatal(err)
	}
	headers := http.Header{"Etag": {`"saved"`}, "Link": {"<" + strings.Replace(url, "page=1&", "page=2&", 1) + `>; rel="next"`}}
	g.rememberConditional(req, &http.Response{StatusCode: http.StatusOK, Header: headers}, []byte(`{"total_count":101,"workflow_runs":{}}`))
	if err := g.SaveConditional(); err != nil {
		t.Fatal(err)
	}
	kinds, err := ReadSavedReplies(t.Context(), path)
	if err != nil || len(kinds) != 1 || kinds[0].Refused != 1 || kinds[0].Unsettled != 0 || kinds[0].First != req.URL.RequestURI() {
		t.Fatalf("%+v, %v", kinds, err)
	}
}
