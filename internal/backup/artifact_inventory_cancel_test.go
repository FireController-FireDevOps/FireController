package backup

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

// checkBundleFiles checks context once after listing the root, once before
// entering its only artifact directory, then for its first artifact.
// Stop classification can re-read Err after this first cancellation.
type artifactScanCancelContext struct {
	context.Context
	checks      int
	cancelledAt int
}

func (c *artifactScanCancelContext) Err() error {
	c.checks++
	if c.checks >= 3 {
		if c.cancelledAt == 0 {
			c.cancelledAt = c.checks
		}
		return context.Canceled
	}
	return nil
}
func TestArtifactInventoryCancellationIsUnavailable(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "review-captures")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "one.json"), []byte("{}"), 0600); err != nil {
		t.Fatal(err)
	}
	expected := map[string]bool{"review-captures/one.json": true}
	if err := checkBundleFiles(t.Context(), root, expected); err != nil {
		t.Fatal("baseline", err)
	}
	ctx := &artifactScanCancelContext{Context: t.Context()}
	err := checkBundleFiles(ctx, root, expected)
	backupCode(t, err, "backup_unavailable")
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("did not retain observed cancellation: %v", err)
	}
	if ctx.cancelledAt != 3 {
		t.Fatalf("did not first cancel at child inventory: %d", ctx.cancelledAt)
	}
}
