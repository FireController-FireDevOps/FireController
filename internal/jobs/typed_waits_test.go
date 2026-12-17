package jobs_test

import (
	"encoding/json"
	"net/http"
	"sync"
	"testing"
)

func TestTypedWaitConcurrentAndStale(t *testing.T) {
	a, _, token, _, base := progressFixture(t)
	var wg sync.WaitGroup
	outcomes := make(chan int, 2)
	for _, reason := range []string{"candidate-a", "candidate-b"} {
		wg.Add(1)
		go func(reason string) {
			defer wg.Done()
			r := a.call(http.MethodPatch, base, token, reason, map[string]any{"expected_revision": 1, "add_blocker": map[string]any{"kind": "text", "text": reason}})
			outcomes <- r.Code
		}(reason)
	}
	wg.Wait()
	close(outcomes)
	counts := map[int]int{}
	for code := range outcomes {
		counts[code]++
	}
	if counts[200] != 1 || counts[409] != 1 {
		t.Fatal(counts)
	}
	type state struct {
		Status   string
		Revision int
		Blockers []struct {
			ID   string
			Kind string
			Text string
		}
	}
	read := func() state {
		r := a.call(http.MethodGet, base+"?include_blockers=true", token, "", nil)
		var s state
		if r.Code != 200 || json.Unmarshal(r.Body.Bytes(), &s) != nil {
			t.Fatalf("%d %s", r.Code, r.Body)
		}
		return s
	}
	s := read()
	if s.Status != "blocked" || s.Revision != 2 || len(s.Blockers) != 1 {
		t.Fatalf("%#v", s)
	}
	normal := a.call(http.MethodGet, base, token, "", nil)
	var plain map[string]json.RawMessage
	if normal.Code != 200 || json.Unmarshal(normal.Body.Bytes(), &plain) != nil || plain["blockers"] != nil {
		t.Fatalf("%d %s", normal.Code, normal.Body)
	}
	req := map[string]any{"expected_revision": 2, "clear_blocker": map[string]any{"id": s.Blockers[0].ID, "reason": "Candidate inspected."}}
	first := a.call(http.MethodPatch, base, token, "typed-clear", req)
	if first.Code != 200 {
		t.Fatalf("%d %s", first.Code, first.Body)
	}
	replay := a.call(http.MethodPatch, base, token, "typed-clear", req)
	if replay.Code != 200 || replay.Body.String() != first.Body.String() {
		t.Fatalf("%d %s", replay.Code, replay.Body)
	}
	s = read()
	if s.Status != "active" || s.Revision != 3 || s.Blockers == nil || len(s.Blockers) != 0 {
		t.Fatalf("%#v", s)
	}
}

func TestTypedWaitRefusesUnavailableKindsAndNull(t *testing.T) {
	a, _, token, _, base := progressFixture(t)
	for _, add := range []map[string]any{
		{"kind": "ci", "pull_number": 123},
		{"kind": "pr_merged", "pull_number": 123},
		{"kind": "text", "text": "Never accepted", "job_id": nil},
		{"kind": "text", "text": "Never accepted", "unexpected": true},
		{"kind": "text", "text": " "},
	} {
		r := a.call(http.MethodPatch, base, token, "invalid-wait", map[string]any{"expected_revision": 1, "add_blocker": add})
		if r.Code != 400 {
			t.Fatalf("%#v: %d %s", add, r.Code, r.Body)
		}
	}
}

func TestClearCompletedHumanWaitDoesNotReblockOrWakeDependent(t *testing.T) {
	for _, kind := range []string{"text", "person"} {
		t.Run(kind, func(t *testing.T) {
			a, project, token, worker, base := progressFixture(t)
			jobsPath := "/api/v1/projects/" + project + "/jobs"
			var source receipt
			created := a.call(http.MethodPost, jobsPath, token, "create-completed-wait", map[string]any{"title": "Prerequisite"})
			progressOK(t, created, http.StatusCreated)
			decodeResponse(t, created, &source)
			sourcePath := jobsPath + "/" + source.ID
			add := map[string]any{"kind": kind, "text": "Retained approval request"}
			if kind == "person" {
				add["worker_id"] = worker
			}
			progressOK(t, a.call(http.MethodPatch, sourcePath, token, "add-wait", map[string]any{"expected_revision": 1, "add_blocker": add}), 200)
			progressOK(t, a.call(http.MethodPatch, base, token, "depend-on-source", map[string]any{"expected_revision": 1, "worker_id": worker, "status": "active", "blocked_by": []string{source.ID}}), 200)
			progressOK(t, a.call(http.MethodPatch, sourcePath, token, "complete-source", map[string]any{"expected_revision": 2, "status": "completed"}), 200)
			type jobWithWaits struct {
				jobValue
				Blockers []struct{ ID string }
			}
			read := func(path string) jobWithWaits {
				t.Helper()
				r := a.call(http.MethodGet, path+"?include_blockers=true", token, "", nil)
				progressOK(t, r, 200)
				var got jobWithWaits
				decodeResponse(t, r, &got)
				return got
			}
			before, dependent := read(sourcePath), read(base)
			if before.Status != "completed" || before.Revision != 3 || len(before.Blockers) != 1 || dependent.Status != "active" {
				t.Fatalf("ordinary completion didn't release dependent: %+v %+v", before, dependent)
			}
			events := func(id, event string) int {
				t.Helper()
				var n int
				if err := a.store.DB().QueryRowContext(t.Context(), "SELECT count(*) FROM events WHERE project_id=? AND resource_id=? AND event_type=?", project, id, event).Scan(&n); err != nil {
					t.Fatal(err)
				}
				return n
			}
			waitID := before.Blockers[0].ID
			clear := map[string]any{"id": waitID, "reason": "Retained request resolved"}
			wakes := events(dependent.ID, "job.ready")
			if wakes < 1 {
				t.Fatal("ordinary completion did not produce dependent readiness")
			}
			progressOK(t, a.call(http.MethodPatch, sourcePath, token, "attempt-stale-clear", map[string]any{"expected_revision": 2, "clear_blocker": clear}), 409)
			progressOK(t, a.call(http.MethodPatch, sourcePath, token, "attempt-reopen-clear", map[string]any{"expected_revision": 3, "status": "parked", "clear_blocker": clear}), 400)
			body := map[string]any{"expected_revision": 3, "clear_blocker": clear}
			first := a.call(http.MethodPatch, sourcePath, token, "cleanup-completed-wait", body)
			progressOK(t, first, 200)
			replay := a.call(http.MethodPatch, sourcePath, token, "cleanup-completed-wait", body)
			progressOK(t, replay, 200)
			if replay.Body.String() != first.Body.String() {
				t.Fatal("exact cleanup receipt did not replay")
			}
			after, stillDependent := read(sourcePath), read(base)
			if after.Status != "completed" || after.Revision != 4 || len(after.Blockers) != 0 || stillDependent.Status != "active" || stillDependent.Revision != dependent.Revision ||
				events(dependent.ID, "job.ready") != wakes || events(source.ID, "job.blocker_cleared") != 1 {
				t.Fatalf("cleanup modified dependency lifecycle or lost resolution: %+v %+v", after, stillDependent)
			}
		})
	}
}
