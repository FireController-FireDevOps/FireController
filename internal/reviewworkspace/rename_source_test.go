package reviewworkspace

import "testing"

func TestReconcileRenamePathsRetainsSource(t *testing.T) {
	raw := []string{"notes.md", "old.png", "new.png"}
	renames := make(map[string]string)
	logical, err := reconcileRenamePathsWithSources([]byte("M\x00notes.md\x00R100\x00old.png\x00new.png\x00"), raw, renames)
	if err != nil {
		t.Fatal(err)
	}
	if len(logical) != 2 || logical[0] != "new.png" || logical[1] != "notes.md" {
		t.Fatalf("logical paths: %v", logical)
	}
	if len(renames) != 1 || renames["new.png"] != "old.png" {
		t.Fatalf("rename source: %v", renames)
	}
}
