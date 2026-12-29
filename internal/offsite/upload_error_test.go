package offsite

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/backup"
	"github.com/FireController-FireDevOps/FireController/internal/backupphase"
)

func TestOffsiteUploadAbsenceExitIsTransportFailure(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX transport fixture")
	}
	for _, code := range []int{3, 4} {
		t.Run(fmt.Sprint(code), func(t *testing.T) {
			f := newFixture(t)
			f.bundle(t)
			// A missing-file exit is not proof of absence; the configured fixture
			// answers only the exact archive inspection with a successful empty list.
			script := fmt.Sprintf(`#!/bin/sh
while [ "$#" -gt 0 ] && [ "$1" != lsjson ]; do shift; done
if [ "$#" = 9 ] && [ "$2" = 'cloud:fixture' ] && [ "$3" = --max-depth ] && [ "$4" = 1 ] &&
   [ "$5" = --ignore-case ] && [ "$6" = --include ] && [ "$7" = '/archive.tar.gz' ] &&
   [ "$8" = --include ] && [ "$9" = '/archive.tar.gz/' ]; then
  printf '[]'
  exit 0
fi
printf 'PRIVATE_UPLOAD_ERROR' >&2
exit %d
`, code)
			if err := os.WriteFile(f.c.RcloneBinary, []byte(script), 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(f.c.RcloneConfig, []byte("synthetic configuration"), 0600); err != nil {
				t.Fatal(err)
			}
			tr, err := newTransport(f.c, t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			err = tr.put(t.Context(), filepath.Join(t.TempDir(), "upload"), "cloud:fixture/archive.tar.gz")
			wantCode(t, err, "offsite_transport_failed")
			if errors.Is(err, notFound) || strings.Contains(err.Error(), "PRIVATE_UPLOAD_ERROR") {
				t.Fatal("upload error retained absence meaning or provider text", err)
			}
			if _, err = tr.read(t.Context(), "cloud:fixture/receipt.json"); !errors.Is(err, notFound) {
				t.Fatal("missing remote read changed meaning", err)
			}
			if err = tr.get(t.Context(), "cloud:fixture/archive.tar.gz", filepath.Join(t.TempDir(), "download")); !errors.Is(err, notFound) {
				t.Fatal("missing download changed meaning", err)
			}
			if err = tr.remove(t.Context(), "cloud:fixture/archive.tar.gz"); err != nil {
				t.Fatal("already absent deletion stopped succeeding", err)
			}
			_, err = push(t.Context(), f.c, nil)
			wantCode(t, err, "offsite_transport_failed")
			s := state(t, f.c)
			if s.LastAttempt == nil || s.LastAttempt.State != "failed" || s.LastAttempt.Reason != "offsite_transport_failed" || s.Pending == nil || s.LastSuccess != nil || len(s.Owned) != 0 {
				t.Fatal("upload failure lost safe diagnostic or original pending work", s)
			}
		})
	}
}

func TestOffsiteDeployRequestDoesNotMaskTransferFailure(t *testing.T) {
	ctx, cancel := context.WithCancelCause(t.Context())
	cancel(backupphase.ErrCancelledByDeploy)
	if deployInterrupted(ctx, failure("offsite_transport_failed")) || deployInterrupted(ctx, failure("offsite_storage_unavailable")) || deployInterrupted(ctx, nil) {
		t.Fatal("unrelated failure classified as cancellation")
	}
	if !deployInterrupted(ctx, context.Canceled) || !deployInterrupted(ctx, failure("offsite_cancelled")) {
		t.Fatal("deploy cancellation not recognized")
	}
	if deployInterrupted(t.Context(), context.Canceled) {
		t.Fatal("caller cancellation classified as deploy")
	}
}

// Exercise production stop points with each first cause. Context cleanup,
// wrapping and a later deploy must not change which result the ledger sees.
func TestBackupStopProvenance(t *testing.T) {
	f := newFixture(t)
	// Windows resolves the executable before checking cancellation.
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	transport := &rclone{c: f.c, work: t.TempDir()}
	transport.c.RcloneBinary = executable
	for name, stopAt := range map[string]func(context.Context) error{
		"creation": func(ctx context.Context) error {
			_, err := backup.Create(ctx, f.store, f.dir, f.c.SourceRoot)
			return err
		},
		"validation": func(ctx context.Context) error { _, err := backup.Inspect(ctx, f.c.SourceRoot); return err },
		"archive":    func(ctx context.Context) error { _, err := packVerified(ctx, backup.Summary{}, "", f.c); return err },
		"admission":  func(ctx context.Context) error { _, err := pushPrepared(ctx, f.c, nil, nil); return err },
		"upload":     func(ctx context.Context) error { return transport.put(ctx, "file", "remote") },
		"retention":  func(ctx context.Context) error { return (&session{}).prune(ctx, false) },
		"health": func(ctx context.Context) error {
			_, err := ReadStatusAndWriteHealth(ctx, "", "", "", time.Minute)
			return err
		},
	} {
		t.Run(name, func(t *testing.T) {
			for _, want := range []backupphase.Stop{backupphase.CallerStop, backupphase.TimeoutStop, backupphase.DeployStop} {
				ctx, cancel := context.WithCancelCause(t.Context())
				switch want {
				case backupphase.CallerStop:
					cancel(context.Canceled)
				case backupphase.TimeoutStop:
					expired, done := context.WithDeadline(ctx, time.Now().Add(-time.Second))
					defer done()
					ctx = expired
				case backupphase.DeployStop:
					cancel(backupphase.ErrCancelledByDeploy)
				}
				err := stopAt(ctx)
				cancel(nil)
				later, request := context.WithCancelCause(t.Context())
				request(backupphase.ErrCancelledByDeploy)
				wrapped := fmt.Errorf("operation: %w", err)
				if got := transferStop(later, wrapped); got != want {
					t.Fatalf("stop %v became %v after deploy: %v", want, got, err)
				}
				hard := failure("offsite_storage_unavailable")
				for _, mixed := range []error{errors.Join(wrapped, hard), errors.Join(hard, wrapped), fmt.Errorf("outer: %w", errors.Join(wrapped, hard))} {
					if got := transferStop(later, mixed); got != backupphase.NoStop {
						t.Fatalf("failure became stop %v", got)
					}
					wantCode(t, transferFailure(later, mixed, "offsite_archive_invalid"), "offsite_archive_invalid")
				}
			}
		})
	}
}
