package instancehealth

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/core"
)

func TestBranchPushReservationSharesFullPageWithRepeat(t *testing.T) {
	ctx := t.Context()
	store, err := core.Open(ctx, filepath.Join(t.TempDir(), "private"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if err := EnsureSchema(ctx, store); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 14, 10, 0, 0, 0, time.UTC)
	if err := store.BackgroundWrite(ctx, func(ctx context.Context, tx *sql.Tx) error {
		for i := range 21 {
			project := fmt.Sprintf("sample-%02d", i)
			if i == 19 {
				project = "restored/project name"
			}
			if _, err := tx.ExecContext(ctx, "INSERT INTO projects VALUES(?,?,?,?)", project, project, i+1, "owner/sample"); err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, "INSERT INTO project_watched_branches VALUES(?, '[\"main\"]', 1, 'synthetic', ?)", project, stamp(now)); err != nil {
				return err
			}
			subject := branchSubject(project, "main")
			if err := observe(ctx, tx, now, observation{kind: branchCIKind, subject: subject, severity: "critical", detail: "synthetic"}, nil); err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, "UPDATE instance_health_issues SET id=? WHERE subject=?", fmt.Sprintf("issue-%02d", i), subject); err != nil {
				return err
			}
			if i >= 19 {
				if _, err := tx.ExecContext(ctx, "UPDATE instance_health_issues SET last_push_at=? WHERE subject=?", stamp(now.Add(-time.Duration(50-i)*time.Hour)), subject); err != nil {
					return err
				}
			}
			if i == 20 {
				if _, err := tx.ExecContext(ctx, "UPDATE instance_health_issues SET state='resolved',resolved_at=? WHERE subject=?", stamp(now.Add(-time.Minute)), subject); err != nil {
					return err
				}
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	var titles []string
	push := NewPusher("https://unused.invalid/synthetic", &http.Client{Transport: syntheticHealthPushTransport(func(r *http.Request) (*http.Response, error) {
		titles = append(titles, r.Header.Get("Title"))
		return nil, errors.New("synthetic temporary notification refusal")
	})})
	m := New(store, Config{Now: func() time.Time { return now }, Pusher: push})
	repeat := false
	for range 2 {
		titles = nil
		if err := m.pushFor(ctx, now, branchDelivery, false); !errors.Is(err, ErrScheduledPush) {
			t.Fatalf("expected retryable delivery errors: %v", err)
		}
		if len(titles) != 20 || !strings.Contains(titles[0], "(issue-20)") {
			t.Fatalf("wrong bounded page or reserved clearance: %v", titles)
		}
		for _, title := range titles {
			repeat = repeat || strings.Contains(title, "restored/project name main") && strings.Contains(title, "(issue-19)")
		}
	}
	if !repeat {
		t.Fatal("due repeat for the exact restored project did not receive a turn")
	}
}

func TestBranchContactOccurrenceUsesRetainedCohort(t *testing.T) {
	before := branchState{RepositoryID: 42, Failed: []string{"build", "docs"}}
	if shouldNotifyBranchFailure(before, before) {
		t.Fatal("an unchanged retained cohort cannot retire contact coverage")
	}
	after := branchState{RepositoryID: 42, Failed: []string{"docs"}}
	if !shouldNotifyBranchFailure(before, after) {
		t.Fatal("a confirmed replacement must retire prior coverage")
	}
}

func TestPendingBranchOpeningKeepsContactCoverageUntilConfirmedTransition(t *testing.T) {
	ctx := t.Context()
	store, err := core.Open(ctx, filepath.Join(t.TempDir(), "private"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if err := EnsureSchema(ctx, store); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	const subject = "sample main"
	if err := store.BackgroundWrite(ctx, func(ctx context.Context, tx *sql.Tx) error {
		if err := observe(ctx, tx, now, observation{kind: branchCIKind, subject: subject, severity: "warning", detail: "synthetic"}, nil); err != nil {
			return err
		}
		issue, err := openBranchEpisode(ctx, tx, subject)
		if err != nil {
			return err
		}
		old := branchOperatorOpening{Issue: issue.ID, Project: "sample", Transition: "first", FailureSet: "cohort", contactSubject: subject}
		if err := writeBranchOperatorOpening(ctx, tx, subject, old); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, "INSERT INTO metadata(key,value) VALUES(?,?)", branchOpeningKey(subject), "covered"); err != nil {
			return err
		}
		newer := branchOperatorOpening{Project: "sample", Transition: "second", FailureSet: "subset", contactSubject: subject}
		if err := persistBranchOperatorOpening(ctx, tx, subject, newer, false); err != nil {
			return err
		}
		var count int
		if err := tx.QueryRowContext(ctx, "SELECT COUNT(*) FROM metadata WHERE key=?", branchOpeningKey(subject)).Scan(&count); err != nil {
			return err
		}
		if count != 1 {
			t.Fatal("incomplete observation removed pending coverage")
		}
		if err := persistBranchOperatorOpening(ctx, tx, subject, newer, true); err != nil {
			return err
		}
		if err := tx.QueryRowContext(ctx, "SELECT COUNT(*) FROM metadata WHERE key=?", branchOpeningKey(subject)).Scan(&count); err != nil {
			return err
		}
		if count != 0 {
			t.Fatal("a confirmed different cohort kept stale coverage")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestClearanceOnlySelectionHasIndependentStorageDiagnostic(t *testing.T) {
	ctx := t.Context()
	store, err := core.Open(ctx, filepath.Join(t.TempDir(), "private"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	// Without its table the local clearance query cannot select a page.
	if _, err := store.DB().ExecContext(ctx, "DROP TABLE instance_health_issues"); err != nil {
		t.Fatal(err)
	}
	push := NewPusher("https://unused.invalid/synthetic", &http.Client{Transport: syntheticHealthPushTransport(func(*http.Request) (*http.Response, error) {
		t.Error("a failed clearance query must not send")
		return nil, errors.New("unexpected synthetic send")
	})})
	m := New(store, Config{Pusher: push})
	err = m.pushFor(ctx, time.Now().UTC(), branchDelivery, true)
	if !errors.Is(err, ErrBranchPushClearanceFallback) || errors.Is(err, ErrBranchPushWatchRead) || errors.Is(err, ErrScheduledPush) {
		t.Fatalf("wrong clearance-only storage diagnostic: %v", err)
	}
}
