package inbox_test

import (
	"database/sql"
	"path/filepath"
	"testing"

	"github.com/FireController-FireDevOps/FireController/internal/backup"
	"github.com/FireController-FireDevOps/FireController/internal/inbox"
)

func TestCurrentInboxUTF16AllocatorFencesPreserveNormalDeliveryAndBackup(t *testing.T) {
	f := setupWithInboxEncoding(t, inbox.EnsureSchema, true)
	ctx := t.Context()
	const boundary int64 = 1000000000
	// Model a current database whose previously allocated IDs are already
	// large. Move only the ordinary monotone allocators and their cutover
	// fences, before sending any messages; no older schema is installed.
	tx, err := f.store.DB().BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	for _, name := range []string{"events", "inbox_messages"} {
		var previous int64
		err := tx.QueryRowContext(ctx, "SELECT seq FROM sqlite_sequence WHERE name=?", name).Scan(&previous)
		if err == sql.ErrNoRows {
			_, err = tx.ExecContext(ctx, "INSERT INTO sqlite_sequence(name,seq) VALUES (?,?)", name, boundary)
		} else if err == nil {
			if previous >= boundary {
				t.Fatalf("fixture allocator %s started beyond the boundary: %d", name, previous)
			}
			_, err = tx.ExecContext(ctx, "UPDATE sqlite_sequence SET seq=? WHERE name=?", boundary, name)
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	for _, key := range []string{inbox.NativeWorkerHandlingCutoverKey, inbox.WorkerCreationCutoverKey} {
		result, err := tx.ExecContext(ctx, "UPDATE metadata SET value=CAST(? AS TEXT) WHERE key=?", boundary, key)
		if err != nil {
			t.Fatal(err)
		}
		if n, err := result.RowsAffected(); n != 1 || err != nil {
			t.Fatalf("fixture fence %s update: %d, %v", key, n, err)
		}
		var bytes int
		if err := tx.QueryRowContext(ctx, "SELECT length(CAST(value AS BLOB)) FROM metadata WHERE key=?", key).Scan(&bytes); err != nil || bytes != 20 {
			t.Fatalf("fixture fence %s is not a ten-digit UTF-16 value: %d, %v", key, bytes, err)
		}
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if err := inbox.EnsureSchema(ctx, f.store); err != nil {
		t.Fatalf("canonical current Inbox fences failed startup: %v", err)
	}
	workerMessage := f.send(f.a, f.clientA, f.sender, f.recipient, "Normal delivery after a high allocator fence", "", "")
	controllerMessage := controllerNotice(t, f, "current-high-fence", f.recipient, "Normal controller notice after a high allocator fence")
	for _, id := range []string{workerMessage.ID, controllerMessage} {
		if outcome := f.transition(f.a, f.clientA, f.recipient, id, "ack", "").Outcome; outcome != "acknowledged" {
			t.Fatalf("high-fence acknowledgement for %s returned %q", id, outcome)
		}
		var sequence int64
		if err := f.store.DB().QueryRowContext(ctx, "SELECT sequence FROM inbox_messages WHERE project_id=? AND id=?", f.a, id).Scan(&sequence); err != nil || sequence <= boundary {
			t.Fatalf("normal delivery did not allocate after the retained fence: %d, %v", sequence, err)
		}
	}
	if err := inbox.ValidateSnapshot(ctx, f.store.DB()); err != nil {
		t.Fatalf("current snapshot failed after valid delivery: %v", err)
	}
	b, err := backup.Create(ctx, f.store, f.directory, filepath.Join(t.TempDir(), "bundle"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := backup.Inspect(ctx, b.Path); err != nil {
		t.Fatalf("inspect canonical current Inbox bundle: %v", err)
	}
}
