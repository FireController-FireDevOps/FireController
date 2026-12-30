package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/client"
)

func TestFirstBacklogWakeAfterSnapshotFailure(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "cursors.json")
	openCursorStore(path).set("another-worker", "previous")
	old := cursors
	cursors = openCursorStore(path)
	defer func() { cursors = old }()

	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	id := "worker_" + strings.Repeat("a", 32)
	var attempts atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/v1/instance":
			fmt.Fprint(w, `{"instance_id":"instance"}`)
		case "/api/v1/projects/project/inbox/" + id + "/snapshot":
			if attempts.Add(1) == 1 {
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			}
			item := client.InboxItem{ID: "message", ConversationID: "conversation", SenderWorkerID: "sender", RecipientWorkerID: id, Kind: "report", CreatedAt: time.Now().UTC().Format(time.RFC3339)}
			_ = json.NewEncoder(w).Encode(client.InboxSnapshot{Inbox: client.Page[client.InboxItem]{Items: []client.InboxItem{item}}, EventCursor: "head"})
		case "/api/v1/projects/project/message-events/stream":
			cancel() // The snapshot must already have scheduled the unread wake.
		default:
			t.Errorf("unexpected request: %s", r.URL.Path)
			cancel()
		}
	}))
	defer server.Close()
	worker := &Worker{Name: "test", Profile: "test", ProfilesFile: filepath.Join(dir, "profiles.json"), key: "instance/project/" + id}
	profiles := fmt.Sprintf(`{"version":1,"profiles":{"test":{"server_url":%q,"instance_id":"instance","project_id":"project","worker_id":%q,"credential_file":"test.token"}}}`, server.URL, id)
	if err := os.WriteFile(worker.ProfilesFile, []byte(profiles), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "test.token"), []byte("synthetic-wake-test-credential"), 0o600); err != nil {
		t.Fatal(err)
	}
	n := newNotifier(&Config{}, worker, cursors)
	listen(ctx, worker, n, nil)
	batch := n.take()
	if attempts.Load() != 2 || batch.messages != 1 || batch.cursor != "head" || cursors.get(worker.key) != "" {
		t.Fatalf("expected one pending backlog wake after retry, attempts=%d batch=%+v saved=%q", attempts.Load(), batch, cursors.get(worker.key))
	}
	n.finish(batch, false)
	if cursors.get(worker.key) != "head" {
		t.Fatal("delivered backlog was not checkpointed")
	}
}

type delayedWakeReporter struct{ fakeReporter }

func (r *delayedWakeReporter) ReportHealthIssue(ctx context.Context, key, worker, kind, state, detail, reference string) (client.HealthReport, error) {
	time.Sleep(2 * time.Second)
	return r.fakeReporter.ReportHealthIssue(ctx, key, worker, kind, state, detail, reference)
}

func TestUsageFailureDuringDeliveryReportRetriesJob(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r, _ := newUsageRig(t)
		r.fine(100)
		var done int64
		target := "chat"
		n := hostNotifier(t, nil, &fakeReporter{}, &target, func(string, string) error {
			done = time.Now().Unix()
			return nil
		})
		n.worker.manager = &delayedWakeReporter{}
		n.usage = r.gate
		r.gate.turn = func(context.Context, string, int64) (codexTurn, error) {
			turn := codexTurn{Status: "failed", CompletedAt: &done}
			_ = json.Unmarshal([]byte(`{"codexErrorInfo":"usageLimitExceeded"}`), &turn.Error)
			return turn, nil
		}
		n.signal(0, 1)
		n.fire(t.Context())
		time.Sleep(turnWatchEvery + time.Second)
		synctest.Wait()
		if got := n.take(); got.jobs != 1 || r.gate.state.HeldSince.IsZero() {
			t.Fatalf("turn failed before health reporting finished, expected one held job, got %+v", got)
		}
	})
}
