package jobs_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"reflect"
	"strings"
	"sync"
	"testing"

	"github.com/FireController-FireDevOps/FireController/internal/core"
	"github.com/FireController-FireDevOps/FireController/internal/jobblocker"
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

func TestTypedWaitReadPreservesWriterGeneratedID(t *testing.T) {
	a, _, token, _, base := progressFixture(t)
	const note = "Finish assessment."
	progressOK(t, a.call(http.MethodPatch, base, token, "add-wait", map[string]any{
		"expected_revision": 1, "add_blocker": map[string]any{"kind": "text", "text": note},
	}), 200)
	read := func() jobblocker.Entry {
		t.Helper()
		r := a.call(http.MethodGet, base+"?include_blockers=true", token, "", nil)
		progressOK(t, r, 200)
		var got struct {
			Blockers []jobblocker.Entry
		}
		decodeResponse(t, r, &got)
		if len(got.Blockers) != 1 || got.Blockers[0].Kind != jobblocker.Text || got.Blockers[0].Text != note {
			t.Fatal(got.Blockers)
		}
		return got.Blockers[0]
	}
	first := read()
	if !strings.HasPrefix(first.ID, "blocker_") || len(first.ID) != len("blocker_")+32 || read().ID != first.ID {
		t.Fatalf("live view did not preserve the generated wait ID: %q", first.ID)
	}
}

func TestTypedWaitReadRejectsAnUnsupportedRetainedID(t *testing.T) {
	a, project, token, _, base := progressFixture(t)
	r := a.call(http.MethodGet, base, token, "", nil)
	progressOK(t, r, 200)
	var current jobValue
	decodeResponse(t, r, &current)
	const legacyLabel = "archive.note"
	if _, err := a.store.DB().ExecContext(t.Context(), `INSERT INTO job_typed_blockers(project_id,job_id,id,kind,detail) VALUES(?,?,?,'text',?)`,
		project, current.ID, legacyLabel, "Retained annotation"); err != nil {
		t.Fatal(err)
	}
	progressOK(t, a.call(http.MethodGet, base+"?include_blockers=true", token, "", nil), http.StatusInternalServerError)
	progressOK(t, a.call(http.MethodGet, base, token, "", nil), http.StatusOK)
}

func TestTypedWaitReadRecoversOversizedRetainedSet(t *testing.T) {
	a, project, token, _, base := progressFixture(t)
	var current jobValue
	r := a.call(http.MethodGet, base, token, "", nil)
	progressOK(t, r, 200)
	decodeResponse(t, r, &current)
	var prerequisites []string
	for i := 0; i < jobblocker.MaxEntries; i++ {
		var created receipt
		r := a.call(http.MethodPost, "/api/v1/projects/"+project+"/jobs", token, fmt.Sprintf("create-prerequisite-%d", i), map[string]any{"title": "Retained prerequisite"})
		progressOK(t, r, 201)
		decodeResponse(t, r, &created)
		prerequisites = append(prerequisites, created.ID)
	}
	progressOK(t, a.call(http.MethodPatch, base, token, "set-prerequisites", map[string]any{"expected_revision": current.Revision, "blocked_by": prerequisites}), 200)
	// A disposable compatibility fixture represents a stored set spanning old
	// and current write limits, without assuming a live downgrade is supported.
	retained := core.NewID("blocker")
	for i, id := range []string{retained, core.NewID("blocker")} {
		if _, err := a.store.DB().ExecContext(t.Context(), `INSERT INTO job_typed_blockers(project_id,job_id,id,kind,detail) VALUES(?,?,?,'text',?)`, project, current.ID, id, fmt.Sprintf("Retained operator wait %d", i)); err != nil {
			t.Fatal(err)
		}
	}
	read := func(want int) int64 {
		t.Helper()
		r := a.call(http.MethodGet, base+"?include_blockers=true", token, "", nil)
		progressOK(t, r, 200)
		var got struct {
			Revision int64
			Blockers []jobblocker.Entry
		}
		decodeResponse(t, r, &got)
		if len(got.Blockers) != want {
			t.Fatalf("wanted %d, got %d", want, len(got.Blockers))
		}
		if want > 21 {
			found := false
			for _, b := range got.Blockers {
				if b.ID == retained {
					found = true
				}
			}
			if !found {
				t.Fatal("retained wait ID was hidden")
			}
		}
		return got.Revision
	}
	rev := read(22)
	progressOK(t, a.call(http.MethodPatch, base, token, "over-limit-add", map[string]any{"expected_revision": rev, "add_blocker": map[string]any{"kind": "text", "text": "Not allowed to grow"}}), 400)
	progressOK(t, a.call(http.MethodPatch, base, token, "clear-retained", map[string]any{"expected_revision": rev, "clear_blocker": map[string]any{"id": retained, "reason": "Stored wait confirmed complete"}}), 200)
	read(21)
}

func TestTypedWaitOverflowAuditIsAtomicAndPrivate(t *testing.T) {
	a, project, token, _, base := progressFixture(t)
	readToken := a.grant(project, "wait-history-reader", "read")
	progressOK(t, a.call(http.MethodPatch, base, token, "audit-add-wait", map[string]any{
		"expected_revision": 1, "add_blocker": map[string]any{"kind": "text", "text": "Private audit fixture"},
	}), http.StatusOK)
	type view struct {
		Revision int
		Status   string
		Blockers []jobblocker.Entry
	}
	read := func() view {
		t.Helper()
		w := a.call(http.MethodGet, base+"?include_blockers=true", readToken, "", nil)
		progressOK(t, w, http.StatusOK)
		var got view
		decodeResponse(t, w, &got)
		return got
	}
	state := read()
	if state.Revision != 2 || state.Status != "blocked" || len(state.Blockers) != 1 {
		t.Fatal("wait not installed", state)
	}
	reason := strings.Repeat("\u5b57&", 1024)
	req := func(text string) map[string]any {
		return map[string]any{"expected_revision": 2, "clear_blocker": map[string]any{
			"id": state.Blockers[0].ID, "reason": text,
		}}
	}
	withoutWrite := a.call(http.MethodPatch, base, readToken, "audit-read-only", req(reason))
	progressOK(t, withoutWrite, http.StatusForbidden)
	progressOK(t, a.call(http.MethodPatch, base, token, "audit-too-long", req(reason+"x")), http.StatusBadRequest)
	db := a.store.DB()
	if _, err := db.Exec(`CREATE TRIGGER refuse_audit_write BEFORE INSERT ON job_typed_wait_audit_v1
 BEGIN SELECT RAISE(ABORT,'isolated audit write refusal'); END`); err != nil {
		t.Fatal(err)
	}
	before := progressState(t, a)
	const retryKey = "audit-release-exact"
	failed := a.call(http.MethodPatch, base, token, retryKey, req(reason))
	if failed.Code < 500 {
		t.Fatal("incomplete audit must surface write failure", failed.Code)
	}
	if _, err := db.Exec("DROP TRIGGER refuse_audit_write"); err != nil {
		t.Fatal(err)
	}
	if got := read(); !reflect.DeepEqual(state, got) || !reflect.DeepEqual(before, progressState(t, a)) {
		t.Fatal("failed audit committed wait release, history, event, or receipt", got)
	}
	first := a.call(http.MethodPatch, base, token, retryKey, req(reason))
	progressOK(t, first, http.StatusOK)
	replay := a.call(http.MethodPatch, base, token, retryKey, req(reason))
	progressOK(t, replay, http.StatusOK)
	if first.Body.String() != replay.Body.String() {
		t.Fatal("review receipt replay changed response")
	}
	if after := read(); after.Revision != 3 || after.Status != "active" || len(after.Blockers) != 0 {
		t.Fatal("successful audit did not release original wait", after)
	}
	var got []byte
	var payload string
	var exactActor bool
	if err := db.QueryRow(`SELECT d.reason,e.payload_json,e.actor_id=h.actor_id FROM job_typed_wait_audit_v1 d
 JOIN events e ON e.sequence=d.event_sequence
 JOIN job_history h ON h.project_id=e.project_id AND h.job_id=e.resource_id AND h.revision=e.revision
 WHERE e.project_id=? AND e.revision=3 AND e.event_type='job.blocker_cleared'`, project).Scan(&got, &payload, &exactActor); err != nil ||
		string(got) != reason || len(payload) > core.MaxEventPayloadBytes || !exactActor {
		t.Fatal("exact audit bytes or authority were not preserved", err)
	}
	for _, query := range []string{
		"SELECT count(*) FROM job_typed_wait_audit_v1",
		"SELECT count(*) FROM events WHERE event_type='job.blocker_cleared'",
	} {
		var count int
		if err := db.QueryRow(query).Scan(&count); err != nil || count != 1 {
			t.Fatal("request replay duplicated audit", count, err)
		}
	}
	var hasPrivateReason func(any) bool
	hasPrivateReason = func(value any) bool {
		switch value := value.(type) {
		case string:
			return strings.Contains(value, "\u5b57&")
		case []any:
			for _, child := range value {
				if hasPrivateReason(child) {
					return true
				}
			}
		case map[string]any:
			for _, child := range value {
				if hasPrivateReason(child) {
					return true
				}
			}
		}
		return false
	}
	for _, suffix := range []string{"/history", "/history/3"} {
		response := a.call(http.MethodGet, base+suffix, readToken, "", nil)
		progressOK(t, response, http.StatusOK)
		body := response.Body.String()
		var decoded any
		if err := json.Unmarshal(response.Body.Bytes(), &decoded); err != nil {
			t.Fatalf("ordinary history %s returned invalid JSON: %v", suffix, err)
		}
		if hasPrivateReason(decoded) || strings.Contains(body, "reason_storage") ||
			strings.Contains(body, "reason_sha256") || strings.Contains(body, "cleared_blocker") {
			t.Fatal("ordinary history widened visibility")
		}
	}
}
