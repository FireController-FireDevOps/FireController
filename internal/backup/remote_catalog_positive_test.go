package backup

import (
	"path/filepath"
	"testing"
)

func TestRemoteCatalogBackupAcceptsBaseAndOrdinaryWritableLookups(t *testing.T) {
	ctx := t.Context()
	f := newRestoreFixture(t)
	if err := ValidateSource(ctx, f.dir); err != nil {
		t.Fatalf("current base with remote domains absent: %v", err)
	}
	if err := f.store.EnsureOAuthSchema(ctx); err != nil {
		t.Fatal(err)
	}
	if err := f.store.EnsureConnectorEventsSchema(ctx); err != nil {
		t.Fatal(err)
	}
	for _, ddl := range []string{
		"CREATE INDEX local_label_lookup ON credential_labels(label)",
		"CREATE INDEX local_project_archive_lookup ON project_archives(archived_at)",
		"CREATE INDEX local_branch_revision_lookup ON project_watched_branches(revision)",
		"CREATE INDEX local_oauth_grant_lookup ON oauth_access_tokens(grant_id)",
		"CREATE INDEX local_subscription_expiry_lookup ON connector_event_subscriptions(expires_at)",
	} {
		if _, err := f.store.DB().ExecContext(ctx, ddl); err != nil {
			t.Fatal(err)
		}
	}
	if err := ValidateSource(ctx, f.dir); err != nil {
		t.Fatalf("current catalog with ordinary lookup indexes: %v", err)
	}
	bundle := restoreBundle(t, f)
	destination := filepath.Join(t.TempDir(), "inactive")
	if restored, err := Restore(ctx, bundle.Path, destination); err != nil || restored.State != "inactive" {
		t.Fatalf("inactive restore of ordinary lookup catalogs: state=%q err=%v", restored.State, err)
	}
}
