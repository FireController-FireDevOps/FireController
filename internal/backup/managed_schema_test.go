package backup

import (
	"testing"
)

func TestManagedPublicationSchemaUpgradesToBaseline(t *testing.T) {
	f, m := newManagedFixture(t, 1)
	for _, statement := range []string{
		`DROP TABLE managed_backup_publications`,
		`CREATE TABLE managed_backup_publication_holds(bundle_id TEXT PRIMARY KEY,destination TEXT NOT NULL,source_instance_id TEXT NOT NULL,manifest_sha256 TEXT NOT NULL,summary_json TEXT NOT NULL)`,
		`CREATE INDEX managed_backup_publication_destination ON managed_backup_publication_holds(destination,source_instance_id)`,
		`UPDATE metadata SET value='1' WHERE key='schema:managed_backup_publications'`,
	} {
		if _, err := f.store.DB().Exec(statement); err != nil {
			t.Fatal(err)
		}
	}
	if err := EnsureManagedSchema(t.Context(), f.store); err != nil {
		t.Fatal(err)
	}
	// A backup validates the whole schema against a new database's.
	if err := m.attempt(t.Context()); err != nil {
		t.Fatal(err)
	}
}
