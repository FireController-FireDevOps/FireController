package inbox_test

import (
	"net/http"
	"strings"
	"testing"

	"github.com/FireController-FireDevOps/FireController/internal/jobs"
)

func TestIndirectJobRecipientMustFitStoredInboxIdentity(t *testing.T) {
	f := setup(t)
	if err := jobs.EnsureSchema(t.Context(), f.store); err != nil {
		t.Fatal(err)
	}
	jobs.Register(f.mux, f.store)
	createJob := func(worker, key string) string {
		t.Helper()
		if _, err := f.store.DB().Exec("INSERT INTO workers(project_id,id,name) VALUES(?,?,?)", f.a, worker, key); err != nil {
			t.Fatal(err)
		}
		var receipt struct{ ID string }
		decode(t, f.request(http.MethodPost, f.path(f.a, "jobs"), f.clientA, f.sender, key, map[string]any{"title": "Actual assigned work", "worker_id": worker}), http.StatusCreated, &receipt)
		return receipt.ID
	}
	count := func(query string, args ...any) int {
		t.Helper()
		var value int
		if err := f.store.DB().QueryRow(query, args...).Scan(&value); err != nil {
			t.Fatal(err)
		}
		return value
	}
	// The retained Jobs envelope permits a 257-byte worker identity. Inbox's
	// immutable reader permits only 256 bytes, independently of rune count.
	validWorker := strings.Repeat("é", 128)
	oversizedWorker := validWorker + "x"
	validJob := createJob(validWorker, "valid-worker-job")
	oversizedJob := createJob(oversizedWorker, "oversized-worker-job")
	baseline := count("SELECT count(*) FROM events WHERE project_id=?", f.a)
	send := func(job, key string) map[string]any {
		t.Helper()
		var out map[string]any
		decode(t, f.request(http.MethodPost, f.path(f.a, "messages"), f.clientA, f.sender, key, map[string]any{"recipient_worker_id": "job:" + job, "body": "native delivery"}), http.StatusCreated, &out)
		return out
	}
	badKey := "unreadable-recipient"
	errorCode(t, f.request(http.MethodPost, f.path(f.a, "messages"), f.clientA, f.sender, badKey, map[string]any{"recipient_worker_id": "job:" + oversizedJob, "body": "native delivery"}), http.StatusBadRequest, "validation_failed")
	for _, table := range []string{"inbox_messages", "inbox_conversations", "inbox_recipient_state"} {
		if got := count("SELECT count(*) FROM "+table+" WHERE project_id=?", f.a); got != 0 {
			t.Fatalf("refusal retained %d %s rows", got, table)
		}
	}
	if count("SELECT count(*) FROM events WHERE project_id=?", f.a) != baseline ||
		count("SELECT count(*) FROM receipts WHERE project_id=? AND operation='messages.send' AND key=?", f.a, badKey) != 0 {
		t.Fatal("refusal retained a mutation receipt or event")
	}
	got := send(validJob, "readable-recipient")
	if got["recipient_worker_id"] != validWorker {
		t.Fatal("valid boundary recipient not retained")
	}
	id := got["id"].(string)
	var read map[string]any
	decode(t, f.request(http.MethodGet, f.path(f.a, "messages/"+id), f.clientA, f.sender, "", nil), http.StatusOK, &read)
	if read["recipient_worker_id"] != validWorker {
		t.Fatal("valid boundary recipient not readable")
	}
}
