package instancehealth

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/benhook1013/FireController/internal/core"
	"github.com/benhook1013/FireController/internal/reviewexec"
	"github.com/benhook1013/FireController/internal/reviews"
)

type syntheticHealthPushTransport func(*http.Request) (*http.Response, error)

func (f syntheticHealthPushTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestBranchPushUsesCurrentWatchAndRetainsIndependentClearance(t *testing.T) {
	for _, mode := range []string{"normal", "no-reader", "detector-failure", "initial-watch-error", "watch-error-after-first-push"} {
		t.Run(mode, func(t *testing.T) {
			failReconcile := mode == "detector-failure"
			initialWatchError := mode == "initial-watch-error"
			laterWatchError := mode == "watch-error-after-first-push"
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
				watch := `["watched","removed-after-selection"]`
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
				if strings.HasPrefix(title, "FireController critical: ") {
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
			} else if failReconcile {
				if checkErr, _, pushErr := monitor.check(ctx); checkErr == nil || pushErr != nil {
					t.Fatalf("detector=%v push=%v", checkErr, pushErr)
				}
			} else if err := monitor.push(ctx, now); initialWatchError || laterWatchError {
				var watchErr branchOpeningWatchReadError
				if !errors.As(err, &watchErr) {
					t.Fatalf("expected watch read error, got %v", err)
				}
			} else if err != nil {
				t.Fatal(err)
			}
			var clear, watched int
			for _, title := range titles {
				switch {
				case strings.HasPrefix(title, "FireController cleared: ") && strings.Contains(title, "project cleared"):
					clear++
				case strings.HasPrefix(title, "FireController critical: ") && strings.Contains(title, "project watched"):
					watched++
				default:
					t.Fatalf("unexpected synthetic push %q", title)
				}
			}
			wantWatched := 1
			if failReconcile || initialWatchError || mode == "no-reader" {
				wantWatched = 0
			}
			if clear != 1 || watched != wantWatched {
				t.Fatalf("unexpected synthetic pushes: %v", titles)
			}
			var persisted string
			if err := store.DB().QueryRowContext(ctx, "SELECT clear_pushed_at FROM instance_health_issues WHERE subject='project cleared'").Scan(&persisted); err != nil || persisted == "" {
				t.Fatalf("clear receipt=%q err=%v", persisted, err)
			}
		})
	}
}
