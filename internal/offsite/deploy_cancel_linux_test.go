package offsite

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"log/slog"
	"math/rand/v2"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/backuphealth"
	"github.com/FireController-FireDevOps/FireController/internal/backupphase"
	"golang.org/x/sys/unix"
)

type deployCancelTransport struct {
	transport
	phase   string
	started chan struct{}
}

func (p deployCancelTransport) put(ctx context.Context, local, key string) error {
	if (p.phase == "upload" || p.phase == "upload reply") && strings.HasSuffix(key, "/archive.tar.gz") {
		if p.phase == "upload reply" {
			if err := p.transport.put(ctx, local, key); err != nil {
				return err
			}
		}
		close(p.started)
		<-ctx.Done()
		return ctx.Err()
	}
	return p.transport.put(ctx, local, key)
}

func (p deployCancelTransport) get(ctx context.Context, key, local string, limits ...int64) error {
	if p.phase == "verification" && strings.HasSuffix(key, "/archive.tar.gz") {
		if err := os.WriteFile(local, []byte("interrupted download"), 0600); err != nil {
			return err
		}
		close(p.started)
		<-ctx.Done()
		return ctx.Err()
	}
	return p.transport.get(ctx, key, local, limits...)
}

func TestDeployCancelsOffsiteAtSafePoint(t *testing.T) {
	for _, name := range []string{"pack", "upload", "upload reply with newer source", "verification", "verification with newer source"} {
		t.Run(name, func(t *testing.T) {
			phase, newer := strings.CutSuffix(name, " with newer source")
			f, b, configs, providers := batchFixture(t)
			for i := range configs {
				configs[i].Keep, configs[i].MaxBundleBytes = 2, 64<<20
			}
			b.PhaseLease = batchTestLeasePath(t)
			lease, err := os.OpenFile(b.PhaseLease, os.O_CREATE|os.O_EXCL|os.O_RDWR, 0600)
			if err != nil {
				t.Fatal(err)
			}
			defer lease.Close()
			if _, err := pushBatch(t.Context(), b, configs, providers); err != nil {
				t.Fatalf("seed offsite batch: %#v", err)
			}
			target := 0
			if phase == "upload" {
				target = len(configs) - 1
			}
			c, provider := configs[target], providers[target]
			before := state(t, c)
			latestKey := c.Remote + "/" + c.InstanceID + "/latest.json"
			latest, err := provider.read(t.Context(), latestKey)
			if err != nil {
				t.Fatal(err)
			}
			var largeCaptureDir string
			var phases bytes.Buffer
			if phase == "pack" {
				defer captureDeployLogs(slog.NewJSONHandler(&phases, nil))()
				// Compressible random captures give the compressor enough work
				// to observe real writes before the cancellation poll fires.
				largeCaptureDir = filepath.Join(f.dir, "review-captures")
				if err := os.Mkdir(largeCaptureDir, 0700); err != nil {
					t.Fatal(err)
				}
				random := rand.NewChaCha8([32]byte{1})
				body := make([]byte, 16<<20)
				for i := range 3 {
					_, _ = random.Read(body)
					for j := range body {
						body[j] &= 15
					}
					name := filepath.Join(largeCaptureDir, fmt.Sprintf("review_attempt_%032x.json", i+1))
					if err := os.WriteFile(name, body, 0600); err != nil {
						t.Fatal(err)
					}
				}
			}
			next := f.bundle(t)
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			probe := deployCancelTransport{transport: provider, phase: phase, started: make(chan struct{})}
			cancelling := append([]transport(nil), providers...)
			cancelling[target] = probe
			type outcome struct {
				BatchResult
				err error
			}
			done := make(chan outcome, 1)
			go func() {
				result, err := pushBatch(ctx, b, configs, cancelling)
				done <- outcome{result, err}
			}()
			if phase == "pack" {
				for {
					paths, _ := filepath.Glob(filepath.Join(b.StateDir, "work", "archive-*", "shared.tar.gz"))
					if len(paths) == 1 {
						if info, err := os.Stat(paths[0]); err == nil && info.Size() >= 1<<20 {
							break
						}
					}
					select {
					case result := <-done:
						t.Fatalf("pack ended before contention: %+v", result)
					case <-ctx.Done():
						t.Fatal("did not reach packing")
					case <-time.After(5 * time.Millisecond):
					}
				}
			} else {
				select {
				case <-probe.started:
				case <-ctx.Done():
					t.Fatalf("did not reach %s", phase)
				}
			}
			if unlock, err := backupphase.TryAcquire(ctx, b.PhaseLease); !errors.Is(err, backupphase.ErrBusy) {
				if unlock != nil {
					unlock()
				}
				t.Fatalf("deploy did not find real phase contention: %v", err)
			}
			region := unix.Flock_t{Type: unix.F_WRLCK, Len: 1}
			if err := unix.FcntlFlock(lease.Fd(), unix.F_OFD_SETLK, &region); err != nil {
				t.Fatal(err)
			}
			unlock, err := backupphase.Acquire(ctx, b.PhaseLease)
			if err != nil {
				t.Fatal(err)
			}
			defer unlock()
			select {
			case got := <-done:
				if got.err != nil || got.State != backupphase.CancelledByDeploy || len(got.Destinations) != target+1 || got.Destinations[target].Result.State != backupphase.CancelledByDeploy {
					t.Fatalf("wrong cancellation outcome: %+v", got)
				}
			case <-ctx.Done():
				t.Fatal("canceled batch did not settle")
			}
			after := state(t, c)
			actual, err := provider.read(ctx, latestKey)
			if err != nil || !bytes.Equal(actual, latest) || after.LastAttempt.State != backupphase.CancelledByDeploy ||
				after.LastSuccess == nil || *after.LastSuccess != *before.LastSuccess || after.RetentionReason != "" {
				t.Fatalf("cancellation changed verified state: %+v %v", after, err)
			}
			spool := filepath.Join(c.StateDir, "pending.tar.gz")
			clean := []string{filepath.Join(b.StateDir, "work"), filepath.Join(c.StateDir, "work")}
			prefix := c.Remote + "/" + c.InstanceID + "/" + next.ID + "/"
			if phase != "pack" {
				if after.Pending == nil || after.Pending.ID != next.ID {
					t.Fatal("lost the pending upload on cancellation")
				}
				local, err := os.ReadFile(spool)
				if err != nil || len(local) == 0 {
					t.Fatal("missing pending archive", err)
				}
				uploaded, err := provider.read(ctx, prefix+"archive.tar.gz")
				if phase == "upload" {
					if !errors.Is(err, notFound) {
						t.Fatal("upload had not sent any bytes", err)
					}
				} else if err != nil || !bytes.Equal(local, uploaded) {
					t.Fatal("pending bytes differ from the uploaded archive", err)
				}
				if _, err := provider.read(ctx, prefix+"receipt.json"); !errors.Is(err, notFound) {
					t.Fatal("unverified upload has a receipt", err)
				}
			} else {
				if after.Pending != nil {
					t.Fatal("cancelled packing retained pending intent")
				}
				clean = append(clean, spool)
			}
			for _, p := range clean {
				if _, err := os.Stat(p); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("deploy received custody before cleanup: %s %v", p, err)
				}
			}
			if phase == "pack" {
				packCancelled := false
				for _, line := range strings.Split(phases.String(), "\n") {
					if strings.Contains(line, `"msg":"Offsite batch phase outcome"`) && strings.Contains(line, `"phase":"archive_pack"`) {
						packCancelled = strings.Contains(line, `"failed":true,"cancelled":true`)
						break
					}
				}
				if !packCancelled {
					t.Fatal("the pack did not stop during cancellation")
				}
				key := c.Remote + "/" + c.InstanceID + "/" + next.ID + "/archive.tar.gz"
				if _, err := provider.read(ctx, key); !errors.Is(err, notFound) {
					t.Fatalf("packing did not stop before remote upload: %v", err)
				}
			}
			now := time.Now().UTC()
			mirror := backuphealth.Mirror{Version: 1, Label: "Offsite", InstanceID: c.InstanceID, ObservedAt: now.Format(time.RFC3339Nano),
				MaxAgeSeconds: 3600, LastSnapshotAt: after.LastSuccess.SnapshotFinishedAt, AttemptState: after.LastAttempt.State, LastAttemptAt: after.LastAttempt.FinishedAt}
			if health := backuphealth.Offsite(mirror, c.InstanceID, now); health.State != "healthy" {
				t.Fatalf("normal cancellation raised an unhealthy status: %+v", health)
			}
			unlock()
			if err := lease.Close(); err != nil {
				t.Fatal(err)
			}
			if phase == "upload" {
				// Simulate a second deploy already waiting for the next batch.
				// A recent verified copy does not hold the deploy: it cancels again.
				secondDeploy, err := os.OpenFile(b.PhaseLease, os.O_RDWR, 0)
				if err != nil {
					t.Fatal(err)
				}
				defer secondDeploy.Close()
				if err := unix.FcntlFlock(secondDeploy.Fd(), unix.F_OFD_SETLK, &region); err != nil {
					t.Fatal(err)
				}
				if got, err := pushBatch(ctx, b, configs, providers); err != nil || got.State != backupphase.CancelledByDeploy {
					t.Fatalf("fresh offsite copy held a waiting deploy: %+v %v", got, err)
				}
				// Once deploys have starved the destination, the last
				// destination must still reach its verified result.
				batchNow = func() time.Time { return time.Now().Add(offsiteStarvationBound + time.Hour) }
				defer func() { batchNow = time.Now }()
				if got, err := pushBatch(ctx, b, configs, providers); err != nil || len(got.Destinations) != len(configs) ||
					state(t, c).LastSuccess.ID != next.ID {
					t.Fatalf("second deploy prevented a starved retry: %+v %v", got, err)
				}
				if got, err := pushBatch(ctx, b, configs, providers); err != nil || got.State != backupphase.CancelledByDeploy {
					t.Fatalf("completed retry did not restore normal deploy cancellation: %+v %v", got, err)
				}
				return
			}
			if largeCaptureDir != "" {
				if err := os.RemoveAll(largeCaptureDir); err != nil {
					t.Fatal(err)
				}
				next = f.bundle(t)
			}
			if newer {
				f.bundle(t)
			}
			if got, err := pushBatch(t.Context(), b, configs, providers); err != nil || len(got.Destinations) != 3 ||
				state(t, c).LastSuccess == nil || state(t, c).LastSuccess.ID != next.ID {
				t.Fatalf("next scheduled batch did not publish: %+v %v", got, err)
			}
			if phase != "pack" {
				resumed := state(t, c)
				if resumed.Pending != nil || *resumed.LastSuccess != *after.Pending {
					t.Fatal("retry did not settle the interrupted upload")
				}
				if _, err := provider.read(t.Context(), prefix+"receipt.json"); err != nil {
					t.Fatal("retry left an untracked remote archive", err)
				}
				if _, err := os.Stat(spool); !errors.Is(err, os.ErrNotExist) {
					t.Fatal("settled upload retained local spool", err)
				}
			}
		})
	}
}

func TestDeployBeforeLeaseAllowsOneStarvedRetry(t *testing.T) {
	f, b, configs, providers := batchFixture(t)
	b.PhaseLease = batchTestLeasePath(t)
	lease, err := os.OpenFile(b.PhaseLease, os.O_CREATE|os.O_EXCL|os.O_RDWR, 0600)
	if err != nil {
		t.Fatal(err)
	}
	defer lease.Close()
	if _, err := pushBatch(t.Context(), b, configs, providers); err != nil {
		t.Fatal(err)
	}
	next := f.bundle(t)
	request := unix.Flock_t{Type: unix.F_WRLCK, Len: 1}
	if err := unix.FcntlFlock(lease.Fd(), unix.F_OFD_SETLK, &request); err != nil {
		t.Fatal(err)
	}
	now := time.Now().Add(3 * time.Hour)
	batchNow = func() time.Time { return now }
	defer func() { batchNow = time.Now }()
	for _, cancelled := range []bool{true, false, true} {
		result, err := pushBatch(t.Context(), b, configs, providers)
		if err != nil || (result.State == backupphase.CancelledByDeploy) != cancelled {
			t.Fatalf("cancelled=%v, got %+v err=%v", cancelled, result, err)
		}
		if cancelled && len(result.Destinations) != 0 {
			t.Fatal("expected interruption before lease acquisition")
		}
		if !cancelled {
			if len(result.Destinations) != len(configs) {
				t.Fatal(result)
			}
			for _, c := range configs {
				if got := state(t, c).LastSuccess; got == nil || got.ID != next.ID {
					t.Fatal("starved destination did not advance", got)
				}
			}
		}
	}
}

// Cancel at a synchronous batch phase log, not after a timing guess. For the
// destination outcome, pushPrepared has returned and saved the terminal
// destination ledger before the batch checks cancellation.
type cancelAtBatchPhase struct {
	slog.Handler
	message string
	index   int64
	cancel  func()
}

func (h cancelAtBatchPhase) Handle(ctx context.Context, r slog.Record) error {
	if r.Message == h.message {
		var phase string
		index := int64(-1)
		r.Attrs(func(a slog.Attr) bool {
			switch a.Key {
			case "phase":
				phase = a.Value.String()
			case "destination":
				index = a.Value.Int64()
			}
			return true
		})
		if phase == "destination" && index == h.index {
			h.cancel()
		}
	}
	return h.Handler.Handle(ctx, r)
}

func captureDeployLogs(handler slog.Handler) func() {
	old, writer, flags := slog.Default(), log.Writer(), log.Flags()
	slog.SetDefault(slog.New(handler))
	return func() {
		slog.SetDefault(old)
		log.SetOutput(writer)
		log.SetFlags(flags)
	}
}

func cancelBatchAtPhase(t *testing.T, b BatchConfig, configs []Config, providers []transport, message string, index int, cause error) (BatchResult, error) {
	t.Helper()
	ctx, cancel := context.WithCancelCause(t.Context())
	defer cancel(nil)
	defer captureDeployLogs(cancelAtBatchPhase{
		Handler: slog.NewTextHandler(io.Discard, nil),
		message: message, index: int64(index), cancel: func() { cancel(cause) },
	})()
	result, err := pushBatch(ctx, b, configs, providers)
	if !errors.Is(context.Cause(ctx), cause) {
		t.Fatal("fixture did not reach cancellation boundary", context.Cause(ctx))
	}
	return result, err
}

func TestDeployBetweenDestinationsRetainsEarliestInterruption(t *testing.T) {
	for _, existing := range []bool{false, true} {
		t.Run(fmt.Sprintf("existing_%v", existing), func(t *testing.T) {
			f, b, configs, providers := batchFixture(t)
			b.PhaseLease = batchTestLeasePath(t)
			lease, err := os.OpenFile(b.PhaseLease, os.O_CREATE|os.O_EXCL|os.O_RDWR, 0600)
			if err != nil {
				t.Fatal(err)
			}
			defer lease.Close()
			if _, err := pushBatch(t.Context(), b, configs, providers); err != nil {
				t.Fatal(err)
			}
			beforeB := state(t, configs[1])
			next := f.bundle(t)
			marker := canonicalBatchWorkspaceOwner(b, configs)
			now := time.Now().UTC()
			first := now
			originalNow := batchNow
			batchNow = func() time.Time { return now }
			defer func() { batchNow = originalNow }()
			if existing {
				if err := rememberInterruption(marker); err != nil {
					t.Fatal(err)
				}
				now = now.Add(10 * time.Minute)
			}
			for _, outcome := range []string{"complete", "unchanged"} {
				got, err := cancelBatchAtPhase(t, b, configs, providers, "Offsite batch phase outcome", 0, backupphase.ErrCancelledByDeploy)
				if err != nil || got.State != backupphase.CancelledByDeploy || len(got.Destinations) != 1 || got.Destinations[0].Result.State != outcome {
					t.Fatalf("partial cancellation masked completed A: %+v %v", got, err)
				}
				if a := state(t, configs[0]); a.LastSuccess.ID != next.ID || a.LastAttempt.State != outcome {
					t.Fatal("A did not durably settle", a)
				}
				if after := state(t, configs[1]); *after.LastSuccess != *beforeB.LastSuccess || *after.LastAttempt != *beforeB.LastAttempt {
					t.Fatal("unvisited B ledger changed", after)
				}
				if stopped, err := interruptedBatch(marker); err != nil || !stopped.Equal(first) {
					t.Fatalf("earliest batch interruption lost: %v %v, want %v", stopped, err, first)
				}
				now = now.Add(20 * time.Minute)
			}
			// An old unvisited copy must eventually hold one uninterrupted
			// retry even when a real deployment request is already waiting.
			now = first.Add(offsiteStarvationBound + time.Minute)
			request := unix.Flock_t{Type: unix.F_WRLCK, Len: 1}
			if err := unix.FcntlFlock(lease.Fd(), unix.F_OFD_SETLK, &request); err != nil {
				t.Fatal(err)
			}
			if got, err := pushBatch(t.Context(), b, configs, providers); err != nil || got.State == backupphase.CancelledByDeploy || len(got.Destinations) != len(configs) {
				t.Fatalf("waiting deploy prevented starved destination: %+v %v", got, err)
			}
			for _, c := range configs {
				if after := state(t, c); after.LastSuccess == nil || after.LastSuccess.ID != next.ID {
					t.Fatal("unvisited destination did not advance", after)
				}
			}
			if stopped, err := interruptedBatch(marker); err != nil || !stopped.IsZero() {
				t.Fatal("fully settled retry did not clear marker", stopped, err)
			}
			if got, err := pushBatch(t.Context(), b, configs, providers); err != nil || got.State != backupphase.CancelledByDeploy || len(got.Destinations) != 0 {
				t.Fatalf("normal deploy cancellation did not resume: %+v %v", got, err)
			}
		})
	}
}

func TestDeployBetweenDestinationsRecordsMarkerWithoutMaskingFailure(t *testing.T) {
	for _, deploy := range []bool{true, false} {
		t.Run(fmt.Sprintf("deploy_%v", deploy), func(t *testing.T) {
			f, b, configs, providers := batchFixture(t)
			b.PhaseLease = batchTestLeasePath(t)
			if err := os.WriteFile(b.PhaseLease, nil, 0600); err != nil {
				t.Fatal(err)
			}
			if _, err := pushBatch(t.Context(), b, configs, providers); err != nil {
				t.Fatal(err)
			}
			f.bundle(t)
			providers[0].(*memoryTransport).corruptDownload = true
			cause := context.Canceled
			if deploy {
				cause = backupphase.ErrCancelledByDeploy
			}
			got, err := cancelBatchAtPhase(t, b, configs, providers, "Offsite batch phase outcome", 0, cause)
			if deploy {
				wantCode(t, err, "offsite_batch_failed")
			} else {
				wantCode(t, err, "offsite_cancelled")
			}
			if got.State == backupphase.CancelledByDeploy || len(got.Destinations) != 1 || got.Destinations[0].Reason == "" {
				t.Fatal("earlier failure was lost or normalized", got, err)
			}
			if stopped, err := interruptedBatch(canonicalBatchWorkspaceOwner(b, configs)); err != nil || stopped.IsZero() == deploy {
				t.Fatalf("wrong interruption marker for deploy=%v: %v %v", deploy, stopped, err)
			}
		})
	}
}

func TestDeployBeforeLastDestinationLedgerRetainsInterruption(t *testing.T) {
	_, b, configs, providers := batchFixture(t)
	b.PhaseLease = batchTestLeasePath(t)
	if err := os.WriteFile(b.PhaseLease, nil, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := pushBatch(t.Context(), b, configs, providers); err != nil {
		t.Fatal(err)
	}
	last := len(configs) - 1
	before := state(t, configs[last])
	got, err := cancelBatchAtPhase(t, b, configs, providers, "Offsite batch phase started", last, backupphase.ErrCancelledByDeploy)
	if err != nil || got.State != backupphase.CancelledByDeploy || len(got.Destinations) != len(configs) ||
		got.Destinations[last].Result.State != backupphase.CancelledByDeploy {
		t.Fatalf("fixture did not produce an undurable last cancellation row: %+v %v", got, err)
	}
	if after := state(t, configs[last]); *after.LastAttempt != *before.LastAttempt {
		t.Fatal("last destination unexpectedly persisted an attempt", after)
	}
	if stopped, err := interruptedBatch(canonicalBatchWorkspaceOwner(b, configs)); err != nil || stopped.IsZero() {
		t.Fatal("response row without durable destination attempt lost marker", stopped, err)
	}
}

type timedOutUpload struct{ transport }

func (timedOutUpload) put(context.Context, string, string) error {
	return failure("offsite_cancelled")
}

func TestDeployAfterDestinationTimeoutPreservesFailure(t *testing.T) {
	_, b, configs, providers := batchFixture(t)
	providers[0] = timedOutUpload{providers[0]}
	got, err := cancelBatchAtPhase(t, b, configs, providers, "Offsite batch phase outcome", 0, backupphase.ErrCancelledByDeploy)
	wantCode(t, err, "offsite_batch_failed")
	if len(got.Destinations) != 1 || got.Destinations[0].Reason != "offsite_cancelled" || got.Destinations[0].Result.State == backupphase.CancelledByDeploy {
		t.Fatal("later deploy masked a destination failure", got)
	}
	if attempt := state(t, configs[0]).LastAttempt; attempt == nil || attempt.State != "failed" || attempt.Reason != "offsite_cancelled" {
		t.Fatal("saved attempt differs from batch result", attempt)
	}
}
