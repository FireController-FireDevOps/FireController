package jobs_test

import (
	"encoding/json"
	"net/http"
	"reflect"
	"strings"
	"testing"
)

func TestJobHistoryStoredStateRefusalAndLegacyShape(t *testing.T) {
	for _, damage := range []string{"syntax", "duplicate", "unicode", "null", "missing", "unknown", "wrong-job", "oversized", "invalid-progress", "invalid-progress-blocker", "legacy"} {
		t.Run(damage, func(t *testing.T) {
			a, project, token, _, base := progressFixture(t)
			jobID := strings.TrimPrefix(base, "/api/v1/projects/"+project+"/jobs/")
			var original string
			if err := a.store.DB().QueryRow(`SELECT state_json FROM job_history WHERE project_id=? AND job_id=? AND revision=1`, project, jobID).Scan(&original); err != nil {
				t.Fatal(err)
			}
			var fields map[string]json.RawMessage
			if json.Unmarshal([]byte(original), &fields) != nil {
				t.Fatal("fixture snapshot")
			}
			state := original
			switch damage {
			case "syntax":
				state = `{"title":`
			case "duplicate":
				state = `{"title":"duplicate",` + original[1:]
			case "unicode":
				state = strings.Replace(original, `"brief":`+string(fields["brief"]), `"brief":"\ud800"`, 1)
			case "null":
				fields["brief"] = json.RawMessage(`null`)
			case "missing":
				delete(fields, "worker_id")
			case "unknown":
				fields["unknown"] = json.RawMessage(`true`)
			case "wrong-job":
				fields["id"] = json.RawMessage(`"other-job"`)
			case "oversized":
				state = strings.Repeat(" ", (1<<20)+1) + original
			case "invalid-progress":
				fields["progress"] = json.RawMessage(`{"summary":"x","next":null,"blocker":"","evidence":[]}`)
			case "invalid-progress-blocker":
				fields["progress"] = json.RawMessage(`{"summary":"x","next":"","blocker":false,"evidence":[]}`)
			case "legacy":
				delete(fields, "progress")
			}
			if state == original {
				encoded, err := json.Marshal(fields)
				if err != nil {
					t.Fatal(err)
				}
				state = string(encoded)
			}
			if _, err := a.store.DB().Exec(`UPDATE job_history SET state_json=? WHERE project_id=? AND job_id=? AND revision=1`, state, project, jobID); err != nil {
				t.Fatal(err)
			}
			response := a.call(http.MethodGet, base+"/history", token, "", nil)
			if damage == "legacy" {
				if response.Code != 200 {
					t.Fatalf("supported legacy snapshot refused: %d %s", response.Code, response.Body.String())
				}
				var page struct {
					Items []struct {
						State map[string]json.RawMessage `json:"state"`
					} `json:"items"`
				}
				decodeResponse(t, response, &page)
				if len(page.Items) != 1 {
					t.Fatal("legacy history lost")
				}
				if !reflect.DeepEqual(page.Items[0].State, fields) {
					t.Fatalf("legacy state changed: got %v, want %v", page.Items[0].State, fields)
				}
			} else {
				var failure struct {
					Error struct {
						Code string `json:"code"`
					} `json:"error"`
				}
				decodeResponse(t, response, &failure)
				if response.Code != 500 || failure.Error.Code != "storage_unavailable" {
					t.Fatalf("damaged snapshot response: status=%d code=%s", response.Code, failure.Error.Code)
				}
			}
			var after string
			if err := a.store.DB().QueryRow(`SELECT state_json FROM job_history WHERE project_id=? AND job_id=? AND revision=1`, project, jobID).Scan(&after); err != nil || after != state {
				t.Fatal("history read mutated state", err)
			}
		})
	}
}

func TestArchivedJobReadsPresentEmptyBlockerWithoutRewritingNativeRows(t *testing.T) {
	a, project, token, _, base := progressFixture(t)
	jobID := strings.TrimPrefix(base, "/api/v1/projects/"+project+"/jobs/")
	progressOK(t, a.call("PATCH", base, token, "archive-with-no-blocker", map[string]any{
		"expected_revision": 1,
		"progress":          map[string]any{"summary": "Ordinary update"},
	}), 200)

	progressFrom := func(raw json.RawMessage, presented bool) map[string]json.RawMessage {
		t.Helper()
		var state map[string]json.RawMessage
		if err := json.Unmarshal(raw, &state); err != nil {
			t.Fatal(err)
		}
		var progress map[string]json.RawMessage
		if err := json.Unmarshal(state["progress"], &progress); err != nil {
			t.Fatal(err)
		}
		for _, field := range []string{"summary", "next", "evidence"} {
			if _, ok := progress[field]; !ok {
				t.Fatalf("native progress lacks %s", field)
			}
		}
		blocker, present := progress["blocker"]
		if present != presented || present && string(blocker) != `""` {
			t.Fatalf("unexpected blocker shape: presented=%t blocker=%s", presented, blocker)
		}
		delete(progress, "blocker")
		return progress
	}

	want := make(map[int64]map[string]json.RawMessage, 2)
	rawRows := make(map[int64]string, 2)
	for _, revision := range []int64{1, 2} {
		var raw string
		if err := a.store.DB().QueryRow(
			"SELECT state_json FROM job_history WHERE project_id=? AND job_id=? AND revision=?",
			project, jobID, revision,
		).Scan(&raw); err != nil {
			t.Fatal(err)
		}
		// The stack writer emits explicit empty blockers, while current
		// develop archives omit them. Model both normal retained shapes
		// in this disposable fixture rather than assuming a writer version.
		var state, nested map[string]json.RawMessage
		if err := json.Unmarshal([]byte(raw), &state); err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(state["progress"], &nested); err != nil {
			t.Fatal(err)
		}
		_, hasBlocker := nested["blocker"]
		expectedBlocker := revision == 1
		if hasBlocker != expectedBlocker {
			if expectedBlocker {
				nested["blocker"] = json.RawMessage(`""`)
			} else {
				delete(nested, "blocker")
			}
			var err error
			state["progress"], err = json.Marshal(nested)
			if err != nil {
				t.Fatal(err)
			}
			encoded, err := json.Marshal(state)
			if err != nil {
				t.Fatal(err)
			}
			raw = string(encoded)
			if _, err := a.store.DB().Exec(
				"UPDATE job_history SET state_json=? WHERE project_id=? AND job_id=? AND revision=?",
				raw, project, jobID, revision,
			); err != nil {
				t.Fatal(err)
			}
		}
		rawRows[revision] = raw
		want[revision] = progressFrom(json.RawMessage(raw), expectedBlocker)
	}
	var summary string
	if err := json.Unmarshal(want[2]["summary"], &summary); err != nil || summary != "Ordinary update" {
		t.Fatalf("wrong native update snapshot summary: %q (%v)", summary, err)
	}

	response := a.call(http.MethodGet, base+"/history", token, "", nil)
	progressOK(t, response, 200)
	var page struct {
		Items []struct {
			Revision int64           `json:"revision"`
			State    json.RawMessage `json:"state"`
		} `json:"items"`
	}
	decodeResponse(t, response, &page)
	if len(page.Items) != len(want) {
		t.Fatalf("history returned %d revisions, want %d", len(page.Items), len(want))
	}
	for _, item := range page.Items {
		if !reflect.DeepEqual(progressFrom(item.State, true), want[item.Revision]) {
			t.Fatalf("history changed native progress for revision %d", item.Revision)
		}
		delete(want, item.Revision)
	}
	if len(want) != 0 {
		t.Fatal("history omitted a native revision")
	}

	detail := a.call(http.MethodGet, base+"/history/2", token, "", nil)
	progressOK(t, detail, 200)
	var revision struct {
		State json.RawMessage `json:"state"`
	}
	decodeResponse(t, detail, &revision)
	if !reflect.DeepEqual(progressFrom(revision.State, true), progressFrom(json.RawMessage(rawRows[2]), false)) {
		t.Fatal("revision changed native progress beyond its presented blocker")
	}
	for revision, before := range rawRows {
		var after string
		if err := a.store.DB().QueryRow(
			"SELECT state_json FROM job_history WHERE project_id=? AND job_id=? AND revision=?",
			project, jobID, revision,
		).Scan(&after); err != nil || after != before {
			t.Fatalf("archived read changed retained revision %d: %v", revision, err)
		}
	}
}
