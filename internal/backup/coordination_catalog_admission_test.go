package backup

import (
	"errors"
	"strconv"
	"testing"

	"github.com/FireController-FireDevOps/FireController/internal/coordimport"
	"github.com/FireController-FireDevOps/FireController/internal/core"
)

func TestCoordinationCatalogStartupAndBackupAdmitTextAndOrdinaryMessageLookup(t *testing.T) {
	f, _, _ := messageBackupFixture(t, true)
	var kind, stamp string
	if err := f.store.DB().QueryRow(`SELECT typeof(value),value FROM metadata WHERE key='schema:coordination_import'`).Scan(&kind, &stamp); err != nil || kind != "text" || stamp != strconv.Itoa(coordimport.SchemaVersion) {
		t.Fatalf("first install did not write the current TEXT stamp: %s %q (%v)", kind, stamp, err)
	}
	if _, err := f.store.DB().Exec(`CREATE INDEX coordination_messages_project_lookup ON coordination_import_messages(project_id)`); err != nil {
		t.Fatal(err)
	}
	if err := coordimport.EnsureSchema(t.Context(), f.store); err != nil {
		t.Fatalf("startup refused ordinary lookup index: %v", err)
	}
	if err := ValidateSource(t.Context(), f.dir); err != nil {
		t.Fatalf("actual backup inventory refused ordinary lookup index: %v", err)
	}
	bundle := restoreBundle(t, f)
	if _, err := Inspect(t.Context(), bundle.Path); err != nil {
		t.Fatalf("ordinary stored backup with lookup index was refused: %v", err)
	}
}

func TestCoordinationCatalogStartupAndBackupAgreeOnStampStorageClass(t *testing.T) {
	f := newRestoreFixture(t, coordimport.EnsureSchema)
	stamp := strconv.Itoa(coordimport.SchemaVersion)
	// Same current version number, different SQL storage class. No records
	// are imported or changed in this ordinary local metadata fixture.
	if _, err := f.store.DB().Exec(`UPDATE metadata SET value=? WHERE key='schema:coordination_import'`, []byte(stamp)); err != nil {
		t.Fatal(err)
	}
	var failure *core.Error
	if err := coordimport.EnsureSchema(t.Context(), f.store); !errors.As(err, &failure) || failure.Code != "schema_invalid" {
		t.Fatalf("startup did not classify non-TEXT metadata as incompatible: %v", err)
	}
	failure = nil
	if err := ValidateSource(t.Context(), f.dir); !errors.As(err, &failure) || failure.Code != "backup_invalid" {
		t.Fatalf("actual backup inventory did not refuse incompatible metadata: %v", err)
	}
	var kind string
	if err := f.store.DB().QueryRow(`SELECT typeof(value) FROM metadata WHERE key='schema:coordination_import'`).Scan(&kind); err != nil || kind != "blob" {
		t.Fatalf("rejected startup must leave source metadata intact: %q (%v)", kind, err)
	}
}
