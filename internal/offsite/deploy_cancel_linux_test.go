package offsite

import (
	"bytes"
	"context"
	"errors"
	"fmt"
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
	if p.phase == "upload" && strings.HasSuffix(key, "/archive.tar.gz") {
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
	for _, phase := range []string{"pack", "upload", "verification"} {
		t.Run(phase, func(t *testing.T) {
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
				logger := slog.Default()
				slog.SetDefault(slog.New(slog.NewJSONHandler(&phases, nil)))
				defer slog.SetDefault(logger)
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
				after.Pending != nil || *after.LastSuccess != *before.LastSuccess || after.RetentionReason != "" {
				t.Fatalf("cancellation changed verified state: %+v %v", after, err)
			}
			for _, p := range []string{filepath.Join(b.StateDir, "work"), filepath.Join(c.StateDir, "work"), filepath.Join(c.StateDir, "pending.tar.gz")} {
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
			if got, err := pushBatch(t.Context(), b, configs, providers); err != nil || len(got.Destinations) != 3 ||
				state(t, c).LastSuccess.ID != next.ID {
				t.Fatalf("next scheduled batch did not publish: %+v %v", got, err)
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
