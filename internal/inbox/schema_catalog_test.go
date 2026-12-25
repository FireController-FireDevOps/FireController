package inbox

import (
	"errors"
	"path/filepath"
	"testing"

	"github.com/FireController-FireDevOps/FireController/internal/core"
)

func TestInboxReservedCatalogAcrossObjectKinds(t *testing.T) {
	for _, installed := range []bool{false, true} {
		t.Run(map[bool]string{false: "unstamped", true: "current"}[installed], func(t *testing.T) {
			ctx := t.Context()
			store, err := core.Open(ctx, filepath.Join(t.TempDir(), "state"))
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = store.Close() })
			validate := ValidateUninstalledSchema
			if installed {
				if err := EnsureSchema(ctx, store); err != nil {
					t.Fatal(err)
				}
				validate = ValidateCurrentPhysicalSchema
			}
			for _, ddl := range []string{
				"CREATE TABLE fixture_catalog (value INTEGER)",
				"CREATE INDEX fixture_catalog_lookup ON fixture_catalog(value)",
			} {
				if _, err := store.DB().ExecContext(ctx, ddl); err != nil {
					t.Fatal(err)
				}
			}
			if err := validate(ctx, store.DB()); err != nil {
				t.Fatalf("canonical catalog with unrelated fixture objects was refused: %v", err)
			}
			// A harmless fixture trigger occupies a reserved index name while
			// doing no persistent work. Different kinds can share a name.
			if _, err := store.DB().ExecContext(ctx, "CREATE TRIGGER INBOX_SENDER_PAGE AFTER INSERT ON fixture_catalog BEGIN SELECT 1; END"); err != nil {
				t.Fatal(err)
			}
			var failure *core.Error
			if err := validate(ctx, store.DB()); !errors.As(err, &failure) || failure.Code != "schema_invalid" {
				t.Fatalf("reserved-name metadata mismatch classified as %v", err)
			}
		})
	}
}

func TestAbsentInboxRejectsOrphanMessageAllocator(t *testing.T) {
	ctx := t.Context()
	store, err := core.Open(ctx, filepath.Join(t.TempDir(), "state"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	for _, statement := range []string{
		"CREATE TABLE fixture_unrelated_allocator (id INTEGER PRIMARY KEY AUTOINCREMENT)",
		"INSERT INTO fixture_unrelated_allocator DEFAULT VALUES",
	} {
		if _, err := store.DB().ExecContext(ctx, statement); err != nil {
			t.Fatal(err)
		}
	}
	if err := ValidateUninstalledSchema(ctx, store.DB()); err != nil {
		t.Fatalf("clean absent Inbox with unrelated allocator: %v", err)
	}
	if _, err := store.DB().ExecContext(ctx,
		"INSERT INTO sqlite_sequence(name,seq) VALUES ('inbox_messages',1)"); err != nil {
		t.Fatal(err)
	}
	for _, err := range []error{ValidateUninstalledSchema(ctx, store.DB()), EnsureSchema(ctx, store)} {
		var failure *core.Error
		if !errors.As(err, &failure) || failure.Code != "schema_invalid" {
			t.Fatalf("orphan Inbox allocator classified as %v", err)
		}
	}
	var occupied bool
	if err := store.DB().QueryRowContext(ctx, `SELECT
		EXISTS(SELECT 1 FROM sqlite_schema WHERE name='inbox_messages') OR
		EXISTS(SELECT 1 FROM metadata WHERE key IN ('schema:inbox',?,?))`,
		WorkerCreationCutoverKey, NativeWorkerHandlingCutoverKey).Scan(&occupied); err != nil || occupied {
		t.Fatalf("refused install retained Inbox objects or markers: %t %v", occupied, err)
	}
	// Only reset the synthetic test record; the validators perform no repair.
	if _, err := store.DB().ExecContext(ctx, "DELETE FROM sqlite_sequence WHERE name='inbox_messages'"); err != nil {
		t.Fatal(err)
	}
	if err := EnsureSchema(ctx, store); err != nil {
		t.Fatalf("clean first installation failed: %v", err)
	}
	var unrelated int
	if err := store.DB().QueryRowContext(ctx,
		"SELECT seq FROM sqlite_sequence WHERE name='fixture_unrelated_allocator'").Scan(&unrelated); err != nil || unrelated != 1 {
		t.Fatalf("unrelated allocator changed: %d %v", unrelated, err)
	}
}
