package instancehealth

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/core"
	"github.com/FireController-FireDevOps/FireController/internal/reviewexec"
	"github.com/FireController-FireDevOps/FireController/internal/reviews"
)

type syntheticHealthPushTransport func(*http.Request) (*http.Response, error)

func (f syntheticHealthPushTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestBranchPushUsesCurrentWatchAndRetainsIndependentClearance(t *testing.T) {
	for _, mode := range []string{"normal", "no-reader", "local-detector-failure", "detector-failure", "initial-watch-error", "watch-error-after-first-push", "ambiguous-clear-before-fallback", "clear-receipt-error-before-fallback", "failed-openings", "normal-clear-receipt-error", "opening-receipt-error", "rotate-reserved-clearance"} {
		t.Run(mode, func(t *testing.T) {
			failReconcile := mode == "detector-failure"
			localFailure := mode == "local-detector-failure"
			initialWatchError := mode == "initial-watch-error"
			rotate := mode == "rotate-reserved-clearance"
			failedOpenings := mode == "failed-openings" || rotate
			normalReceiptError := mode == "normal-clear-receipt-error"
			openingReceiptError := mode == "opening-receipt-error"
			receiptError := mode == "clear-receipt-error-before-fallback" || normalReceiptError
			ambiguousClear := mode == "ambiguous-clear-before-fallback" || receiptError || rotate
			laterWatchError := mode == "watch-error-after-first-push" || (ambiguousClear && !normalReceiptError && !rotate)
			ctx := t.Context()
			store, err := core.Open(ctx, filepath.Join(t.TempDir(), "private"))
			if err != nil {
				t.Fatal(err)
			}
			defer store.Close()
			for _, ensure := range []func(context.Context, *core.Store) error{EnsureSchema, reviews.EnsureSchema, reviewexec.EnsureSchema} {
				if err := ensure(ctx, store); err != nil {
					t.Fatal(err)
				}
			}
			now := time.Date(2026, 12, 14, 10, 0, 0, 0, time.UTC)
			if err := store.BackgroundWrite(ctx, func(ctx context.Context, tx *sql.Tx) error {
				if _, err := tx.ExecContext(ctx, "INSERT INTO projects VALUES('project','project',1,'owner/repo')"); err != nil {
					return err
				}
				for _, branch := range []string{"watched", "removed-after-selection", "unwatched", "cleared"} {
					if err := observe(ctx, tx, now, observation{kind: branchCIKind, subject: branchSubject("project", branch), severity: "critical", detail: branch}, nil); err != nil {
						return err
					}
				}
				if _, err := tx.ExecContext(ctx, `UPDATE instance_health_issues SET id='a-watched' WHERE subject='project watched'`); err != nil {
					return err
				}
				if _, err := tx.ExecContext(ctx, `UPDATE instance_health_issues SET id='b-remove' WHERE subject='project removed-after-selection'`); err != nil {
					return err
				}
				if _, err := tx.ExecContext(ctx, `UPDATE instance_health_issues SET state='resolved', resolved_at=?, last_push_at=? WHERE subject='project cleared'`, stamp(now), stamp(now.Add(-time.Hour))); err != nil {
					return err
				}
				if openingReceiptError {
					if _, err := tx.ExecContext(ctx, `CREATE TRIGGER reject_one_open_receipt BEFORE UPDATE OF last_push_at ON instance_health_issues
 WHEN NEW.id='a-watched' BEGIN SELECT RAISE(ABORT,'synthetic receipt refusal'); END`); err != nil {
						return err
					}
				}
				if receiptError {
					if _, err := tx.ExecContext(ctx, `CREATE TRIGGER reject_one_clear_receipt BEFORE UPDATE OF clear_pushed_at ON instance_health_issues
 WHEN NEW.subject='project ambiguous' BEGIN SELECT RAISE(ABORT,'synthetic receipt refusal'); END`); err != nil {
						return err
					}
				}
				if localFailure {
					if err := observe(ctx, tx, now.Add(-resolvedRetention-time.Hour), observation{kind: "backup_local", subject: "fixture", severity: "warning", detail: "synthetic"}, nil); err != nil {
						return err
					}
					if _, err := tx.ExecContext(ctx, `UPDATE instance_health_issues SET state='resolved',resolved_at=? WHERE kind='backup_local' AND subject='fixture'`, stamp(now.Add(-resolvedRetention-time.Minute))); err != nil {
						return err
					}
					if _, err := tx.ExecContext(ctx, `CREATE TRIGGER refuse_local_prune BEFORE DELETE ON instance_health_issues
 WHEN OLD.kind='backup_local' BEGIN SELECT RAISE(ABORT,'synthetic detector failure'); END`); err != nil {
						return err
					}
				}
				watch := `["watched","removed-after-selection"]`
				if laterWatchError || failedOpenings {
					// Fill the initial page with openings, leaving the
					// independent clearance for the fallback pass.
					for i := 0; i < 3; i++ {
						project := fmt.Sprintf("overflow-%d", i)
						if _, err := tx.ExecContext(ctx, "INSERT INTO projects VALUES(?,?,?,?)", project, project, i+2, "owner/"+project); err != nil {
							return err
						}
						branches := make([]string, 0, 6)
						for j := 0; j < 6; j++ {
							if ambiguousClear && !rotate && i == 2 && j == 5 {
								break
							}
							branch := fmt.Sprintf("branch-%d", j)
							branches = append(branches, branch)
							if err := observe(ctx, tx, now, observation{kind: branchCIKind, subject: branchSubject(project, branch), severity: "critical", detail: branch}, nil); err != nil {
								return err
							}
						}
						raw, err := json.Marshal(branches)
						if err != nil {
							return err
						}
						if _, err := tx.ExecContext(ctx, "INSERT INTO project_watched_branches VALUES(?, ?, 1, 'synthetic', ?)", project, string(raw), stamp(now)); err != nil {
							return err
						}
					}
				}
				if ambiguousClear {
					if err := observe(ctx, tx, now, observation{kind: branchCIKind, subject: branchSubject("project", "ambiguous"), severity: "critical", detail: "ambiguous"}, nil); err != nil {
						return err
					}
					if _, err := tx.ExecContext(ctx, `UPDATE instance_health_issues SET state='resolved', resolved_at=?, last_push_at=? WHERE subject='project ambiguous'`, stamp(now.Add(-time.Minute)), stamp(now.Add(-2*time.Hour))); err != nil {
						return err
					}
				}
				if failReconcile || initialWatchError {
					watch = "invalid stored watch"
				}
				_, err := tx.ExecContext(ctx, "INSERT INTO project_watched_branches VALUES('project', ?, 1, 'synthetic', ?)", watch, stamp(now))
				return err
			}); err != nil {
				t.Fatal(err)
			}
			var titles []string
			client := &http.Client{Transport: syntheticHealthPushTransport(func(r *http.Request) (*http.Response, error) {
				title := r.Header.Get("Title")
				titles = append(titles, title)
				if ambiguousClear && !receiptError && strings.Contains(title, "project ambiguous") {
					return nil, errors.New("ambiguous synthetic delivery")
				}
				if strings.HasPrefix(title, "FireController critical: ") {
					if failedOpenings {
						return nil, errors.New("synthetic opening delivery refused")
					}
					watch := `["watched"]`
					if laterWatchError {
						watch = "invalid stored watch"
					}
					if _, err := store.DB().ExecContext(ctx, `UPDATE project_watched_branches SET branches_json=? WHERE project_id='project'`, watch); err != nil {
						return nil, err
					}
				}
				return &http.Response{StatusCode: 200, Body: http.NoBody}, nil
			})}
			monitor := New(store, Config{Now: func() time.Time { return now }, Pusher: NewPusher("https://unused.invalid/synthetic", client), BranchCI: func(context.Context, string) BranchCIReader { return nil }})
			if mode == "no-reader" {
				monitor.config.BranchCI = nil
				if err := monitor.Check(ctx); err != nil {
					t.Fatal(err)
				}
			} else if failReconcile || localFailure {
				if checkErr, _, pushErr := monitor.check(ctx); checkErr == nil ||
					(failReconcile && !errors.Is(pushErr, ErrBranchPushWatchRead)) ||
					(!failReconcile && pushErr != nil) {
					t.Fatalf("detector=%v push=%v", checkErr, pushErr)
				}
			} else if err := monitor.push(ctx, now); initialWatchError || laterWatchError {
				var watchErr *core.Error
				if !errors.Is(err, ErrBranchPushWatchRead) || !errors.As(err, &watchErr) || watchErr.Code != "storage_unavailable" {
					t.Fatalf("expected classified watch read error, got %v", err)
				}
				if errors.Is(err, ErrBranchPushReceipt) != receiptError {
					t.Fatalf("accepted branch receipt classification mismatch: %v", err)
				}
			} else if normalReceiptError || openingReceiptError {
				if !errors.Is(err, ErrBranchPushReceipt) || errors.Is(err, ErrScheduledPush) || errors.Is(err, ErrBranchPushWatchRead) {
					t.Fatalf("expected only accepted branch receipt failure, got %v", err)
				}
			} else if failedOpenings {
				if !errors.Is(err, ErrScheduledPush) {
					t.Fatalf("expected synthetic opening delivery failures: %v", err)
				}
			} else if err != nil {
				t.Fatal(err)
			}
			if rotate {
				if len(titles) != 20 || !strings.Contains(titles[0], "project ambiguous") {
					t.Fatalf("first reserved slot did not try oldest clearance: %v", titles)
				}
				titles = nil
				if err := monitor.push(ctx, now.Add(time.Minute)); !errors.Is(err, ErrScheduledPush) {
					t.Fatalf("expected synthetic opening failures, got %v", err)
				}
			}
			var clear, watched, ambiguous, independent int
			for _, title := range titles {
				switch {
				case ambiguousClear && strings.HasPrefix(title, "FireController cleared: ") && strings.Contains(title, "project ambiguous"):
					ambiguous++
				case strings.HasPrefix(title, "FireController cleared: ") && strings.Contains(title, "project cleared"):
					clear++
				case laterWatchError && strings.HasPrefix(title, "FireController critical: branch_ci_failed:overflow-"):
					independent++
				case strings.HasPrefix(title, "FireController critical: ") && (failedOpenings || strings.Contains(title, "project watched")):
					watched++
				default:
					t.Fatalf("unexpected synthetic push %q", title)
				}
			}
			wantWatched := 1
			if failedOpenings {
				wantWatched = 19
			}
			if failReconcile || initialWatchError || mode == "no-reader" {
				wantWatched = 0
			}
			// The rotating ordinary page may also retry the earlier refused
			// clearance, but it must not repeat either clearance in one page.
			if rotate {
				wantWatched -= ambiguous
			}
			if laterWatchError && independent == 0 {
				t.Fatalf("watch error suppressed other projects' openings: %v", titles)
			}
			if clear != 1 || watched != wantWatched || ambiguousClear && !rotate && ambiguous != 1 || rotate && ambiguous > 1 {
				t.Fatalf("unexpected synthetic pushes: %v", titles)
			}
			if receiptError || rotate {
				var withheld string
				if err := store.DB().QueryRowContext(ctx, "SELECT clear_pushed_at FROM instance_health_issues WHERE subject='project ambiguous'").Scan(&withheld); err != nil || withheld != "" {
					t.Fatalf("refused or failed clearance had receipt=%q err=%v", withheld, err)
				}
			}
			if openingReceiptError {
				var receipt string
				if err := store.DB().QueryRowContext(ctx, "SELECT last_push_at FROM instance_health_issues WHERE id='a-watched'").Scan(&receipt); err != nil || receipt != "" {
					t.Fatalf("failed opening receipt=%q err=%v", receipt, err)
				}
			}
			var persisted string
			if err := store.DB().QueryRowContext(ctx, "SELECT clear_pushed_at FROM instance_health_issues WHERE subject='project cleared'").Scan(&persisted); err != nil || persisted == "" {
				t.Fatalf("clear receipt=%q err=%v", persisted, err)
			}
		})
	}
}

func TestClearOnlyPushRotatesBoundedPageAndRetriesFailures(t *testing.T) {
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
			at := now.Add(time.Duration(i-21) * time.Minute)
			subject := branchSubject(fmt.Sprintf("project-%02d", i), "sample")
			if err := observe(ctx, tx, at, observation{kind: branchCIKind, subject: subject, severity: "critical", detail: "synthetic"}, nil); err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, `UPDATE instance_health_issues SET state='resolved',resolved_at=?,last_push_at=? WHERE subject=?`, stamp(at), stamp(at.Add(-time.Minute)), subject); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	var sent []string
	pusher := NewPusher("https://unused.invalid/synthetic", &http.Client{Transport: syntheticHealthPushTransport(func(r *http.Request) (*http.Response, error) {
		sent = append(sent, r.Header.Get("Title"))
		if strings.Contains(sent[len(sent)-1], "project-20 sample") {
			return &http.Response{StatusCode: http.StatusOK, Body: http.NoBody}, nil
		}
		return nil, errors.New("synthetic refused delivery")
	})})
	m := New(store, Config{Now: func() time.Time { return now }, Pusher: pusher})
	if err := m.pushFor(ctx, now, branchDelivery, true); !errors.Is(err, ErrScheduledPush) {
		t.Fatalf("first page should report refused sends: %v", err)
	}
	if len(sent) != 20 || !strings.Contains(sent[0], "project-00 sample") || !strings.Contains(sent[19], "project-19 sample") {
		t.Fatalf("unexpected initial page: %v", sent)
	}
	sent = nil
	if err := m.pushFor(ctx, now, branchDelivery, true); !errors.Is(err, ErrScheduledPush) {
		t.Fatalf("second page should report surviving refused sends: %v", err)
	}
	if len(sent) != 20 || !strings.Contains(sent[0], "project-20 sample") || !strings.Contains(sent[1], "project-00 sample") {
		t.Fatalf("clearance page did not rotate and retry: %v", sent)
	}
}

func TestNormalBranchPushRotatesOpeningsAndClearances(t *testing.T) {
	for _, openings := range []bool{true, false} {
		t.Run(fmt.Sprintf("openings=%t", openings), func(t *testing.T) {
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
					if _, err := tx.ExecContext(ctx, "INSERT INTO projects VALUES(?,?,?,?)", project, project, i+1, "owner/"+project); err != nil {
						return err
					}
					if _, err := tx.ExecContext(ctx, "INSERT INTO project_watched_branches VALUES(?, '[\"main\"]', 1, 'synthetic', ?)", project, stamp(now)); err != nil {
						return err
					}
					subject := branchSubject(project, "main")
					if err := observe(ctx, tx, now, observation{kind: branchCIKind, subject: subject, severity: "critical", detail: "synthetic"}, nil); err != nil {
						return err
					}
					if _, err := tx.ExecContext(ctx, `UPDATE instance_health_issues SET id=? WHERE subject=?`, project, subject); err != nil {
						return err
					}
					if !openings || i == 20 {
						// Make the late-sorting row an early clearance witness.
						resolved := now.Add(-time.Duration(i) * time.Minute)
						if _, err := tx.ExecContext(ctx, `UPDATE instance_health_issues SET state='resolved',resolved_at=?,last_push_at=? WHERE subject=?`, stamp(resolved), stamp(now.Add(-time.Hour)), subject); err != nil {
							return err
						}
					}
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			seen := map[string]bool{}
			page := map[string]bool{}
			var firstTitle string
			pusher := NewPusher("https://unused.invalid/synthetic", &http.Client{Transport: syntheticHealthPushTransport(func(r *http.Request) (*http.Response, error) {
				title := r.Header.Get("Title")
				if firstTitle == "" {
					firstTitle = title
				}
				if page[title] {
					t.Errorf("duplicate clearance or opening in one page: %s", title)
				}
				page[title], seen[title] = true, true
				return nil, errors.New("synthetic refused delivery")
			})})
			m := New(store, Config{Now: func() time.Time { return now }, Pusher: pusher})
			for pass := range 2 {
				page = map[string]bool{}
				firstTitle = ""
				if err := m.pushFor(ctx, now, branchDelivery, false); !errors.Is(err, ErrScheduledPush) {
					t.Fatalf("expected pending retryable sends: %v", err)
				}
				if pass == 0 && !strings.Contains(firstTitle, "FireController cleared: branch_ci_failed:sample-20 main") {
					t.Fatalf("reserved clearance was not first: %q", firstTitle)
				}
				if len(page) != 20 {
					t.Fatalf("normal page has %d sends, want 20", len(page))
				}
			}
			if len(seen) != 21 {
				t.Fatalf("normal pages tried %d distinct episodes, want 21", len(seen))
			}
		})
	}
}

func TestNormalBranchPushUsesLiveCutoffAndPrioritizesShortPageClearance(t *testing.T) {
	for _, tc := range []struct {
		name         string
		openings     int
		preselection time.Duration
		clearances   int
		wantClear    int
	}{
		{"expired before selection does not displace an opening", 20, 2 * time.Second, 1, 0},
		{"short page clearance goes first before send consumes window", 1, 0, 1, 1},
		{"all selected clearances go first on a short page", 1, 0, 2, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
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
				for i := range tc.openings + tc.clearances {
					project := fmt.Sprintf("sample-%02d", i)
					if _, err := tx.ExecContext(ctx, "INSERT INTO projects VALUES(?,?,?,?)", project, project, i+1, "owner/"+project); err != nil {
						return err
					}
					if _, err := tx.ExecContext(ctx, `INSERT INTO project_watched_branches VALUES(?, '["main"]', 1, 'synthetic', ?)`, project, stamp(now)); err != nil {
						return err
					}
					subject := branchSubject(project, "main")
					if err := observe(ctx, tx, now, observation{kind: branchCIKind, subject: subject, severity: "critical", detail: "synthetic"}, nil); err != nil {
						return err
					}
					if i >= tc.openings {
						resolved := now.Add(-7*24*time.Hour + time.Second)
						if _, err := tx.ExecContext(ctx, `UPDATE instance_health_issues SET state='resolved',resolved_at=?,last_push_at=? WHERE subject=?`, stamp(resolved), stamp(resolved.Add(-time.Hour)), subject); err != nil {
							return err
						}
					}
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			live := now.Add(tc.preselection)
			var titles []string
			pusher := NewPusher("https://unused.invalid/synthetic", &http.Client{Transport: syntheticHealthPushTransport(func(r *http.Request) (*http.Response, error) {
				titles = append(titles, r.Header.Get("Title"))
				if !strings.HasPrefix(titles[len(titles)-1], "FireController cleared: ") {
					live = live.Add(2 * time.Second)
				}
				return &http.Response{StatusCode: http.StatusOK, Body: http.NoBody}, nil
			})})
			m := New(store, Config{Now: func() time.Time { return live }, Pusher: pusher})
			if err := m.pushFor(ctx, now, branchDelivery, false); err != nil {
				t.Fatal(err)
			}
			if want := tc.openings + tc.wantClear; len(titles) != want {
				t.Fatalf("got %v; want %d attempts", titles, want)
			}
			for i, title := range titles {
				if strings.HasPrefix(title, "FireController cleared: ") != (i < tc.wantClear) {
					t.Fatalf("got %v; want first %d attempts to be clearances", titles, tc.wantClear)
				}
			}
		})
	}
}

func TestNormalPushPrioritizesFirstAlertsAndRotatesTheirOwnGroup(t *testing.T) {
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
	insert := func(prefix string, count int, previouslySent bool) {
		t.Helper()
		if err := store.BackgroundWrite(ctx, func(ctx context.Context, tx *sql.Tx) error {
			for i := range count {
				subject := fmt.Sprintf("%s-%02d", prefix, i)
				if err := observe(ctx, tx, now, observation{kind: "controller_fault", subject: subject, severity: "critical", detail: "synthetic"}, nil); err != nil {
					return err
				}
				if previouslySent {
					if _, err := tx.ExecContext(ctx, `UPDATE instance_health_issues SET last_push_at=? WHERE subject=?`, stamp(now.Add(-48*time.Hour)), subject); err != nil {
						return err
					}
				}
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}
	var titles []string
	pusher := NewPusher("https://unused.invalid/synthetic", &http.Client{Transport: syntheticHealthPushTransport(func(r *http.Request) (*http.Response, error) {
		titles = append(titles, r.Header.Get("Title"))
		return nil, errors.New("synthetic refused delivery")
	})})
	m := New(store, Config{Now: func() time.Time { return now }, Pusher: pusher})
	page := func() []string {
		t.Helper()
		titles = nil
		if err := m.pushFor(ctx, now, nonBranchDelivery, false); !errors.Is(err, ErrScheduledPush) {
			t.Fatalf("expected refusals to stay retryable: %v", err)
		}
		if len(titles) != 20 {
			t.Fatalf("got %d attempts, want 20", len(titles))
		}
		return titles
	}
	insert("repeat", 21, true)
	page() // Establish a cursor among due repeats.
	insert("first", 1, false)
	if got := page()[0]; !strings.Contains(got, "controller_fault:first-00") {
		t.Fatalf("new critical opening did not precede repeats: %q", got)
	}

	insert("another-first", 20, false)
	seen := make(map[string]bool)
	for range 2 {
		for _, title := range page() {
			if strings.Contains(title, "controller_fault:repeat") {
				t.Fatalf("repeat displaced a first alert: %q", title)
			}
			seen[title] = true
		}
	}
	if len(seen) != 21 {
		t.Fatalf("first-alert rotation tried %d distinct openings, want 21", len(seen))
	}
}

func TestConcurrentBranchPushDoesNotSendAnInFlightClearanceTwice(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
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
		if err := observe(ctx, tx, now, observation{kind: branchCIKind, subject: "project sample", severity: "critical", detail: "synthetic"}, nil); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `UPDATE instance_health_issues SET state='resolved',resolved_at=?,last_push_at=? WHERE subject='project sample'`, stamp(now), stamp(now.Add(-time.Minute)))
		return err
	}); err != nil {
		t.Fatal(err)
	}
	started := make(chan struct{}, 1)
	release := make(chan struct{})
	pusher := NewPusher("https://unused.invalid/synthetic", &http.Client{Transport: syntheticHealthPushTransport(func(r *http.Request) (*http.Response, error) {
		select {
		case started <- struct{}{}:
			select {
			case <-release:
			case <-r.Context().Done():
				return nil, r.Context().Err()
			}
		default:
			return nil, errors.New("duplicate in-flight send")
		}
		return &http.Response{StatusCode: http.StatusOK, Body: http.NoBody}, nil
	})})
	m := New(store, Config{Pusher: pusher, Now: func() time.Time { return now }})
	done := make(chan error, 1)
	go func() { done <- m.pushFor(ctx, now, branchDelivery, true) }()
	var releaseOnce sync.Once
	unblock := func() { releaseOnce.Do(func() { close(release) }) }
	defer unblock()
	// Reinsert the signal after synchronization to identify any second send.
	select {
	case <-started:
		started <- struct{}{}
	case err := <-done:
		t.Fatalf("first pass ended before its send: %v", err)
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	if err := m.pushFor(ctx, now, branchDelivery, true); err != nil {
		t.Fatalf("overlapping pass did not yield to the active clearance: %v", err)
	}
	// Unblock the transport and let the first pass persist its receipt.
	unblock()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	if err := m.pushFor(ctx, now, branchDelivery, true); err != nil {
		t.Fatalf("committed clearance was attempted again: %v", err)
	}
}

func TestNormalBranchPushSeeksInSelectionOrderAfterPrioritizingClearance(t *testing.T) {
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
			if _, err := tx.ExecContext(ctx, "INSERT INTO projects VALUES(?,?,?,?)", project, project, i+1, "owner/"+project); err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, "INSERT INTO project_watched_branches VALUES(?, '[\"main\"]', 1, 'synthetic', ?)", project, stamp(now)); err != nil {
				return err
			}
			subject := branchSubject(project, "main")
			if err := observe(ctx, tx, now, observation{kind: branchCIKind, subject: subject, severity: "critical", detail: "synthetic"}, nil); err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, `UPDATE instance_health_issues SET id=? WHERE subject=?`, project, subject); err != nil {
				return err
			}
			if i == 20 {
				if _, err := tx.ExecContext(ctx, `UPDATE instance_health_issues SET last_push_at=? WHERE subject=?`, stamp(now.Add(-24*time.Hour)), subject); err != nil {
					return err
				}
			}
			if i == 18 || i == 19 {
				// Make the late-sorting row an early clearance witness.
				resolved := now.Add(-time.Duration(i) * time.Minute)
				if _, err := tx.ExecContext(ctx, `UPDATE instance_health_issues SET state='resolved',resolved_at=?,last_push_at=? WHERE subject=?`, stamp(resolved), stamp(now.Add(-48*time.Hour)), subject); err != nil {
					return err
				}
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	var titles []string
	pusher := NewPusher("https://unused.invalid/synthetic", &http.Client{Transport: syntheticHealthPushTransport(func(r *http.Request) (*http.Response, error) {
		titles = append(titles, r.Header.Get("Title"))
		return nil, errors.New("temporarily unavailable fixture transport")
	})})
	m := New(store, Config{Now: func() time.Time { return now }, Pusher: pusher})
	for pass := range 2 {
		titles = nil
		if err := m.pushFor(ctx, now, branchDelivery, false); !errors.Is(err, ErrScheduledPush) {
			t.Fatalf("expected routine retryable transport failure: %v", err)
		}
		if len(titles) != 20 || !strings.Contains(titles[0], "cleared:") {
			t.Fatalf("pass %d did not preserve clearance priority and page size: %v", pass, titles)
		}
		repeat := slices.ContainsFunc(titles, func(title string) bool { return strings.Contains(title, "sample-20") })
		if repeat != (pass == 1) {
			t.Fatalf("pass %d repeat delivery = %t, titles: %v", pass, repeat, titles)
		}
	}
}
