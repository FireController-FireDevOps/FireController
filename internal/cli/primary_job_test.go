package cli_test

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/FireController-FireDevOps/FireController/internal/cli"
	"github.com/FireController-FireDevOps/FireController/internal/client"
)

func TestPrimaryJobCommandsUseBoundFocusAndRecoverOriginalKey(t *testing.T) {
	f := setupServiceFixture(t)
	p := f.project(t, "primary-cli")
	worker := f.worker(t, p, "Builder")
	job := f.call(t, "POST", "/api/v1/projects/"+p+"/jobs", f.admin, worker, map[string]any{"title": "Explicit focus", "brief": "PRIVATE_BRIEF", "worker_id": worker})["id"].(string)
	var lose atomic.Bool
	var writes atomic.Int64
	service := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "PUT" && strings.HasSuffix(r.URL.Path, "/primary-job") {
			writes.Add(1)
			if lose.CompareAndSwap(true, false) {
				actual := httptest.NewRecorder()
				f.handler.ServeHTTP(actual, r)
				if actual.Code != 200 {
					t.Errorf("focus did not commit: %d", actual.Code)
				}
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(actual.Code)
				_, _ = io.WriteString(w, "{")
				return
			}
		}
		f.handler.ServeHTTP(w, r)
	}))
	defer service.Close()
	path := mutationProfiles(t, f, service.URL, map[string][2]string{"builder": {p, worker}})
	invoke := func(args ...string) string {
		t.Helper()
		code, out, err := mutationInvoke(t, path, "builder", args...)
		if code != cli.ExitSuccess || err != "" {
			t.Fatalf("primary CLI: %d %s %s", code, out, err)
		}
		return out
	}
	var focus client.PrimaryJob
	if json.Unmarshal([]byte(invoke("jobs", "primary")), &focus) != nil || focus.WorkerID != worker || focus.Revision != 0 || focus.JobID != "" {
		t.Fatal(focus)
	}
	code, out, err := mutationInvoke(t, path, "builder", "jobs", "primary-clear", "--expect-revision", "1", "--key", "initial-stale")
	if code != cli.ExitConflict || out != "" || !strings.Contains(err, "primary_job_revision_conflict") || !strings.Contains(err, `"current_revision":0`) {
		t.Fatal("initial focus conflict lost revision zero", code, out, err)
	}
	beforeLost := writes.Load()
	set := []string{"jobs", "primary-set", job, "--expect-revision", "0", "--key", "primary-once"}
	lose.Store(true)
	code, out, err = mutationInvoke(t, path, "builder", set...)
	if code == cli.ExitSuccess || out != "" || !strings.Contains(err, `"outcome_unknown":true`) || writes.Load() != beforeLost+1 {
		t.Fatal("uncertain PUT was retried or acknowledged", code, out, err)
	}
	var receipt client.PrimaryJobReceipt
	if json.Unmarshal([]byte(invoke(set...)), &receipt) != nil || receipt.ID != worker || receipt.Revision != 1 || receipt.Outcome != "updated" {
		t.Fatal(receipt)
	}
	if json.Unmarshal([]byte(invoke("jobs", "primary")), &focus) != nil || focus.JobID != job || focus.Revision != 1 {
		t.Fatal(focus)
	}
	clear := invoke("jobs", "primary-clear", "--expect-revision", "1", "--key", "primary-clear")
	if strings.Contains(clear, "PRIVATE_BRIEF") || strings.Contains(clear, job) {
		t.Fatal("receipt expanded job context")
	}
	var replay client.PrimaryJobReceipt
	if json.Unmarshal([]byte(invoke(set...)), &replay) != nil || replay != receipt {
		t.Fatal("original receipt changed after clear", replay)
	}
	var history client.Page[client.PrimaryJobHistoryEntry]
	if json.Unmarshal([]byte(invoke("jobs", "primary-history", "--limit", "1")), &history) != nil || len(history.Items) != 1 || history.Items[0].Revision != 2 || history.Items[0].Reason != "cleared" || !history.HasMore {
		t.Fatal(history)
	}
	if json.Unmarshal([]byte(invoke("jobs", "primary-history", "--limit", "1", "--cursor", history.Cursor)), &history) != nil || len(history.Items) != 1 || history.Items[0].Revision != 1 || history.Items[0].JobID != job || history.HasMore {
		t.Fatal(history)
	}
	code, out, err = mutationInvoke(t, path, "builder", "jobs", "primary-set", job, "--expect-revision", "1", "--key", "stale")
	if code != cli.ExitConflict || out != "" || !strings.Contains(err, "primary_job_revision_conflict") || !strings.Contains(err, `"current_revision":2`) {
		t.Fatal("focus conflict details lost", code, out, err)
	}
	if f.resolverHit.Load() != 1 {
		t.Fatal("focus commands performed provider work")
	}
}

func TestPrimaryJobCommandsValidateBeforeProfileIO(t *testing.T) {
	for _, args := range [][]string{
		{"jobs", "primary", "job-one"}, {"jobs", "primary", "--worker", "bad/worker"}, {"jobs", "primary-history", "--limit", "0"}, {"jobs", "primary-history", "--limit", "101"}, {"jobs", "primary-history", "--cursor", " bad"}, {"jobs", "primary-history", "--cursor", ""}, {"jobs", "primary-history", "--limit", "1", "--limit", "2"},
		{"jobs", "primary-set", "job-one", "--key", "explicit"}, {"jobs", "primary-set", "job-one", "--expect-revision", "0"}, {"jobs", "primary-set", "bad/job", "--expect-revision", "0", "--key", "explicit"}, {"jobs", "primary-set", "", "--expect-revision", "0", "--key", "explicit"},
		{"jobs", "primary-clear", "job-one", "--expect-revision", "0", "--key", "explicit"}, {"jobs", "primary-clear", "--expect-revision", "-1", "--key", "explicit"}, {"jobs", "primary-clear", "--expect-revision", "9223372036854775807", "--key", "explicit"}, {"jobs", "primary-clear", "--expect-revision", "0", "--key", "a", "--key", "b"}, {"jobs", "primary-clear", "--expect-revision", "0", "--key", "explicit", "--worker", "bad/worker"},
	} {
		code, out, err := run(append([]string{"--profiles-file", "/unavailable/private.json", "--profile", "absent"}, args...), nil)
		if code != cli.ExitUsage || out != "" || !strings.Contains(err, "invalid_arguments") {
			t.Fatalf("preflight %q: %d %s %s", args, code, out, err)
		}
	}
}

func TestPrimaryJobAndPauseCommandsKeepTheActingWorker(t *testing.T) {
	f := setupServiceFixture(t)
	p := f.project(t, "target-cli")
	actor, target := f.worker(t, p, "Builder"), f.worker(t, p, "Reviewer")
	job := f.call(t, "POST", "/api/v1/projects/"+p+"/jobs", f.admin, actor, map[string]any{"title": "Review", "brief": "Read changes", "worker_id": target})["id"].(string)
	service := httptest.NewServer(f.handler)
	defer service.Close()
	path := mutationProfiles(t, f, service.URL, map[string][2]string{"builder": {p, actor}})
	run := func(result any, args ...string) {
		t.Helper()
		code, out, diagnostic := mutationInvoke(t, path, "builder", args...)
		if code != cli.ExitSuccess || diagnostic != "" || json.Unmarshal([]byte(out), result) != nil {
			t.Fatalf("%v: %d %s %s", args, code, out, diagnostic)
		}
	}
	var focus client.PrimaryJob
	var pause client.WorkerPause
	var set client.PrimaryJobReceipt
	var stopped client.WorkerPauseReceipt
	run(&set, "jobs", "primary-set", job, "--worker", target, "--expect-revision", "0", "--key", "other-focus")
	run(&stopped, "workers", "pause", "--worker", target, "--reason", "review", "--expect-revision", "0", "--key", "other-pause")
	run(&focus, "jobs", "primary", "--worker", target)
	run(&pause, "workers", "pause-state", "--worker", target)
	if set.ID != target || stopped.ID != target || focus.JobID != job || !pause.Paused {
		t.Fatal(set, stopped, focus, pause)
	}
	var jobs client.Page[client.PrimaryJobHistoryEntry]
	var pauses client.Page[client.WorkerPauseHistoryEntry]
	run(&jobs, "jobs", "primary-history", "--worker", target)
	run(&pauses, "workers", "pause-history", "--worker", target)
	if len(jobs.Items) != 1 || jobs.Items[0].WorkerID != target || jobs.Items[0].ActorWorkerID != actor || len(pauses.Items) != 1 || pauses.Items[0].WorkerID != target || pauses.Items[0].ActorWorkerID != actor {
		t.Fatal(jobs, pauses)
	}
	run(&focus, "jobs", "primary")
	run(&pause, "workers", "pause-state")
	if focus.WorkerID != actor || focus.JobID != "" || pause.WorkerID != actor || pause.Paused {
		t.Fatal(focus, pause)
	}
}
