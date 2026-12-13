package backup

import "testing"

func TestRemoteCatalogBackupAcceptsBaseAndOrdinaryOAuthLookup(t *testing.T) {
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
	if _, err := f.store.DB().ExecContext(ctx, "CREATE INDEX local_oauth_grant_lookup ON oauth_access_tokens(grant_id)"); err != nil {
		t.Fatal(err)
	}
	if err := ValidateSource(ctx, f.dir); err != nil {
		t.Fatalf("current remote domains with an ordinary lookup index: %v", err)
	}
}
