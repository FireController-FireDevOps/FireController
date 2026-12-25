package backup

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"testing/synctest"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/core"
)

func TestManagedRetentionSkipsVerificationWithoutPruningCandidate(t *testing.T) {
	for _, count := range []int{1, 2} {
		t.Run(map[int]string{1: "below_keep", 2: "at_keep"}[count], func(t *testing.T) {
			f, m := newManagedFixture(t, 2)
			if reports := runManaged(t, m, count); len(reports) != 0 {
				t.Fatal(reports)
			}
			prior, err := ReadStatus(t.Context(), f.dir)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(prior.LastSuccess.Path, "manifest.json"), []byte("damaged keeper"), 0600); err != nil {
				t.Fatal(err)
			}
			rows, files := backupRows(t, f.store.DB()), restoreTree(t, m.config.Destination)
			m.remove = func(context.Context, string, Manifest) error {
				t.Fatal("no-candidate retention attempted deletion")
				return nil
			}
			if err := m.retain(t.Context()); err != nil {
				t.Fatal("no-candidate retention unnecessarily inspected keeper bytes", err)
			}
			if !reflect.DeepEqual(rows, backupRows(t, f.store.DB())) || !reflect.DeepEqual(files, restoreTree(t, m.config.Destination)) {
				t.Fatal("no-candidate retention changed rows or damaged keeper bytes")
			}
			// The successful no-prune pass grants no present-byte validity.
			if _, err := Inspect(t.Context(), prior.LastSuccess.Path); err == nil {
				t.Fatal("damaged fixture unexpectedly became a usable backup")
			}
		})
	}
}

func TestManagedRetentionGetsFreshBudgetAfterCompletedCreationExpires(t *testing.T) {
	// Advance only the scheduler clock, not the runner's SQLite/restore execution time.
	synctest.Test(t, testManagedRetentionGetsFreshBudgetAfterCompletedCreationExpires)
}

func testManagedRetentionGetsFreshBudgetAfterCompletedCreationExpires(t *testing.T) {
	f, initial := newManagedFixture(t, 1)
	if reports := runManaged(t, initial, 1); len(reports) != 0 {
		t.Fatal(reports)
	}
	previous, err := ReadStatus(t.Context(), f.dir)
	if err != nil {
		t.Fatal(err)
	}
	cfg := initial.config
	cfg.Timeout = 5 * time.Second
	m, err := NewManager(f.store, f.dir, cfg)
	if err != nil {
		t.Fatal(err)
	}
	// Prepare a genuinely verified bundle without racing its validation
	// against the short deadline this test deliberately exhausts. The
	// manager still registers and prunes the real on-disk bundles below.
	fixtureCtx, stopFixture := context.WithTimeout(t.Context(), time.Minute)
	completed, err := m.create(fixtureCtx, f.store, f.dir, cfg.Destination)
	stopFixture()
	if err != nil {
		t.Fatal("could not create the completed fixture bundle", err)
	}
	parent, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	remove := m.remove
	var creationDeadline, retentionDeadline time.Time
	m.create = func(ctx context.Context, _ *core.Store, _, _ string) (createdBundle, error) {
		var ok bool
		creationDeadline, ok = ctx.Deadline()
		if !ok {
			t.Fatal("creation has no bounded context")
		}
		// Preserve actual completed creation evidence while exhausting only
		// that phase's context before managed registration/retention begins.
		<-ctx.Done()
		return completed, nil
	}
	m.remove = func(ctx context.Context, path string, manifest Manifest) error {
		var ok bool
		retentionDeadline, ok = ctx.Deadline()
		parentDeadline, _ := parent.Deadline()
		if !ok || ctx.Err() != nil || !retentionDeadline.After(creationDeadline) || retentionDeadline.After(parentDeadline) || time.Until(retentionDeadline) > cfg.Timeout {
			t.Fatal("retention reused exhausted or unbounded context", retentionDeadline, creationDeadline)
		}
		return remove(ctx, path, manifest)
	}
	if err := m.attempt(parent); err != nil {
		t.Fatal("completed creation consumed retention's phase budget", err)
	}
	if retentionDeadline.IsZero() || parent.Err() != nil {
		t.Fatal("real pruning did not run under the live parent context")
	}
	status, err := ReadStatus(t.Context(), f.dir)
	if err != nil || status.LastSuccess == nil || status.LastSuccess.ID != completed.ID || status.LastAttempt.State != "complete" || status.Retention == nil || status.Retention.State != "complete" {
		t.Fatal("fresh retention budget lost settled success", status, err)
	}
	if _, err := os.Lstat(previous.LastSuccess.Path); !os.IsNotExist(err) {
		t.Fatal("excess verified backup was not pruned", err)
	}
	if _, err := Inspect(t.Context(), status.LastSuccess.Path); err != nil {
		t.Fatal("protected current backup lost validity", err)
	}
}
