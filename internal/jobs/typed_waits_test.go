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
