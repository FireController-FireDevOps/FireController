package reviewworkspace

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

type pruneScanTestEntry string

func (e pruneScanTestEntry) Name() string {
	return string(e)
}

func (e pruneScanTestEntry) IsDir() bool {
	return true
}

func (e pruneScanTestEntry) Type() os.FileMode {
	return os.ModeDir
}

func (e pruneScanTestEntry) Info() (os.FileInfo, error) {
	return nil, nil
}

func TestPruneScanCursorContinuesAcrossPasses(t *testing.T) {
	calls := 0
	cursor := pruneScanCursor{read: func(n int) ([]os.DirEntry, error) {
		calls++
		if n != 64 || calls != 1 {
			t.Fatalf("unexpected page read: %d %d", calls, n)
		}
		return []os.DirEntry{
			pruneScanTestEntry("first"),
			pruneScanTestEntry("second"),
			pruneScanTestEntry("third"),
		}, io.EOF
	}}
	ctx, cancel := context.WithCancel(t.Context())
	first, err := cursor.peek(ctx)
	if err != nil || first == nil || first.Name() != "first" {
		t.Fatal(first, err)
	}
	cancel()
	if _, err := cursor.peek(ctx); !errors.Is(err, context.Canceled) {
		t.Fatal("stopped pass examined another entry", err)
	}
	for _, want := range []string{"first", "second", "third"} {
		entry, err := cursor.peek(t.Context())
		if err != nil || entry == nil || entry.Name() != want {
			t.Fatal(want, entry, err)
		}
		cursor.advance()
	}
	if _, err := cursor.peek(t.Context()); !errors.Is(err, io.EOF) || calls != 1 {
		t.Fatal("scan did not finish its retained page", calls, err)
	}
}

func TestPruneScanCursorKeepsPageReadDuringStop(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	cursor := pruneScanCursor{read: func(n int) ([]os.DirEntry, error) {
		cancel()
		return []os.DirEntry{pruneScanTestEntry("one")}, io.EOF
	}}
	if _, err := cursor.peek(ctx); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	entry, err := cursor.peek(t.Context())
	if err != nil || entry == nil || entry.Name() != "one" {
		t.Fatal(entry, err)
	}
	cursor.advance()
	if _, err := cursor.peek(t.Context()); !errors.Is(err, io.EOF) {
		t.Fatal(err)
	}
}

func TestPruneScanCursorRetainsReadFailureUntilPageExamined(t *testing.T) {
	readFailure := errors.New("read stopped")
	cursor := pruneScanCursor{read: func(n int) ([]os.DirEntry, error) {
		return []os.DirEntry{pruneScanTestEntry("one")}, readFailure
	}}
	entry, err := cursor.peek(t.Context())
	if err != nil || entry == nil || entry.Name() != "one" {
		t.Fatal(entry, err)
	}
	cursor.advance()
	if _, err := cursor.peek(t.Context()); !errors.Is(err, readFailure) {
		t.Fatal("reader failure lost", err)
	}
}

func TestPruneScanCursorReadsNextPageOnlyAfterAdvance(t *testing.T) {
	calls := 0
	cursor := pruneScanCursor{read: func(n int) ([]os.DirEntry, error) {
		calls++
		switch calls {
		case 1:
			return []os.DirEntry{pruneScanTestEntry("one"), pruneScanTestEntry("two")}, nil
		case 2:
			return []os.DirEntry{pruneScanTestEntry("three")}, io.EOF
		default:
			t.Fatal("unnecessary page read")
			return nil, io.EOF
		}
	}}
	for i, want := range []string{"one", "two", "three"} {
		entry, err := cursor.peek(t.Context())
		expectedCalls := 1
		if i == 2 {
			expectedCalls = 2
		}
		if err != nil || entry == nil || entry.Name() != want || calls != expectedCalls {
			t.Fatal(entry, err, calls)
		}
		cursor.advance()
	}
	if _, err := cursor.peek(t.Context()); !errors.Is(err, io.EOF) || calls != 2 {
		t.Fatal(err, calls)
	}
}

func TestScheduledPruneScanKeepsUnexaminedPositionAcrossBoundedStop(t *testing.T) {
	scan := pruneScanSession{phase: 1, cursor: pruneScanCursor{
		pending: []os.DirEntry{pruneScanTestEntry("next")},
	}}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	scan.finishPass(ctx, ctx.Err())
	entry, err := scan.cursor.peek(t.Context())
	if scan.phase != 1 || err != nil || entry == nil || entry.Name() != "next" {
		t.Fatal("stopped pass lost its unexamined position", scan.phase, entry, err)
	}
	scan.finishPass(t.Context(), errors.New("terminal fixture"))
	if scan.phase != 0 || len(scan.cursor.pending) != 0 {
		t.Fatal("terminal failure retained a scan")
	}
}

func TestScheduledPruneScanReturnsToRetiredPhaseAfterIncompleteRemoval(t *testing.T) {
	scan := pruneScanSession{phase: 1, restartRetired: true, cursor: pruneScanCursor{
		pending: []os.DirEntry{pruneScanTestEntry("next")},
	}}
	scan.finishPass(t.Context(), nil)
	if scan.phase != 0 || len(scan.cursor.pending) != 0 {
		t.Fatal("new work remained ahead of retired trees")
	}
	scan.nextPhase()
	if scan.phase != 1 {
		t.Fatal("the ordinary phase did not follow the retired phase")
	}
}

func TestPruneScanCompletedNegativeAdvancesAtPassEnd(t *testing.T) {
	for _, allowed := range []bool{false, true} {
		scan := pruneScanSession{phase: 1, cursor: pruneScanCursor{
			pending: []os.DirEntry{pruneScanTestEntry("current"), pruneScanTestEntry("next")},
		}}
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		scan.cursor.advanceCompletedNegative(allowed)
		scan.finishPass(ctx, ctx.Err())
		want := "next"
		if allowed {
			want = "current"
		}
		entry, err := scan.cursor.peek(t.Context())
		if err != nil || entry == nil || entry.Name() != want {
			t.Fatal(allowed, want, entry, err)
		}
	}
}

func TestScheduledEligibilityInterruptionYieldsWithoutRetiring(t *testing.T) {
	for _, failed := range []bool{false, true} {
		name := "positive result after stop"
		if failed {
			name = "callback context error"
		}
		t.Run(name, func(t *testing.T) {
			root := filepath.Join(t.TempDir(), "isolated")
			workspaces := filepath.Join(root, "workspaces")
			for _, path := range []string{root, filepath.Join(root, "repositories"), workspaces} {
				if err := os.Mkdir(path, 0o700); err != nil {
					t.Fatal(err)
				}
			}
			ids := []string{
				"review_attempt_" + strings.Repeat("1", 32),
				"review_attempt_" + strings.Repeat("2", 32),
				"review_attempt_" + strings.Repeat("3", 32),
			}
			for _, id := range ids {
				if err := os.Mkdir(filepath.Join(workspaces, id), 0o700); err != nil {
					t.Fatal(err)
				}
			}
			m := fixturePruneManager(t, root)
			var scan pruneScanSession
			defer scan.close()
			checked := map[string]int{}
			var blocked string
			for pass := range 4 {
				ctx, cancel := context.WithCancel(t.Context())
				removed, local, err := m.pruneSweepWithScan(ctx, func(ctx context.Context, id string) (bool, error) {
					checked[id]++
					if blocked == "" {
						blocked = id
					}
					if pass < 2 && id == blocked {
						cancel()
						if failed {
							return false, ctx.Err()
						}
						return true, nil
					}
					return false, nil
				}, func(*os.Root, string, string) error {
					t.Fatal("no fixture checkout may be retired")
					return nil
				}, &scan)
				cancel()
				if removed != 0 || local != nil {
					t.Fatalf("fixture cleanup occurred: %d %v", removed, local)
				}
				if pass < 2 {
					if !errors.Is(err, context.Canceled) || len(checked) != 1 || checked[blocked] != pass+1 {
						t.Fatalf("interrupted pass %d: checked=%v err=%v", pass, checked, err)
					}
				} else if err != nil || len(checked) != 3 || checked[blocked] != pass {
					t.Fatalf("yielded pass %d: checked=%v err=%v", pass, checked, err)
				}
			}
			for _, id := range ids {
				if _, err := os.Stat(filepath.Join(workspaces, id)); err != nil {
					t.Fatalf("fixture checkout %q changed: %v", id, err)
				}
			}
		})
	}
}
