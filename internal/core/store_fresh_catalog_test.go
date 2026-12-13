package core

import (
	"path/filepath"
	"testing"
)

func TestFreshCatalogRetainsIncrementalReclamationAndProjectHandlesOnReopen(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "private")
	ctx := t.Context()
	open := func() (string, int) {
		t.Helper()
		s, err := Open(ctx, dir)
		if err != nil {
			t.Fatal(err)
		}
		defer func() {
			if err := s.Close(); err != nil {
				t.Fatal(err)
			}
		}()
		var mode, handles int
		var stamp string
		if err := s.DB().QueryRowContext(ctx, "PRAGMA auto_vacuum").Scan(&mode); err != nil || mode != 2 {
			t.Fatalf("incremental reclamation unavailable: %d, %v", mode, err)
		}
		if err := s.DB().QueryRowContext(ctx, "SELECT value,(SELECT count(*) FROM project_handles) FROM metadata WHERE key='schema:project_handles'").Scan(&stamp, &handles); err != nil || stamp != "1" || handles != 0 {
			t.Fatalf("fresh empty project handle catalog: version=%q, count=%d, err=%v", stamp, handles, err)
		}
		var pages int
		if err := s.DB().QueryRowContext(ctx, "PRAGMA page_count").Scan(&pages); err != nil || pages <= 0 {
			t.Fatalf("catalog unavailable: page_count=%d, err=%v", pages, err)
		}
		return s.InstanceID(), pages
	}
	firstID, _ := open()
	if reopenedID, _ := open(); firstID == "" || reopenedID != firstID {
		t.Fatal("reopen did not preserve the initialized instance")
	}
}
