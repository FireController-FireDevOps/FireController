package fixturestore

import (
	"path/filepath"
	"testing"
)

func TestCopiedAdminCredentialDates(t *testing.T) {
	store := Open(t, filepath.Join(t.TempDir(), "fixture"), "credential-dates")
	var broken int
	if err := store.DB().QueryRow("SELECT count(*) FROM pragma_foreign_key_check").Scan(&broken); err != nil || broken != 0 {
		t.Fatalf("broken references %d, err %v", broken, err)
	}
	var created string
	if err := store.DB().QueryRow("SELECT d.created_at FROM credential_dates d JOIN credentials c ON c.id=d.credential_id WHERE c.is_admin=1").Scan(&created); err != nil || created == "" {
		t.Fatal("missing fixture admin creation date", err)
	}
}
