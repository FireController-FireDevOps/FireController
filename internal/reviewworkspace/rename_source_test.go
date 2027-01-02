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

func TestReconcileRenamePathsHonorsTokenBudget(t *testing.T) {
	raw := []string{"notes.md", "picture.png"}
	records := []byte("M\x00notes.md\x00A\x00picture.png\x00")
	if got, err := reconcileRenamePathsWithinTokenLimit(records, raw, nil, 4); err != nil || len(got) != 2 {
		t.Fatalf("ordinary records at budget: %v, %v", got, err)
	}
	if _, err := reconcileRenamePathsWithinTokenLimit(records, raw, nil, 3); err != errVerification {
		t.Fatalf("expected rejection below the normal record size, got %v", err)
	}
}

func TestReconcileRenamePathsRequiresMatchingMetadata(t *testing.T) {
	records := []byte("M\x00notes.md\x00A\x00picture.png\x00")
	raw := []string{"notes.md", "picture.png"}
	if got, err := reconcileRenamePaths(records, raw); err != nil || len(got) != 2 {
		t.Fatalf("matching metadata: %v, %v", got, err)
	}
	raw[1] = "drawing.png"
	if _, err := reconcileRenamePaths(records, raw); err != errVerification {
		t.Fatalf("expected mismatched metadata rejection, got %v", err)
	}
}
