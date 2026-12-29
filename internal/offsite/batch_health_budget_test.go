package offsite

import (
	"context"
	"errors"
	"path/filepath"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/backupphase"
)

func TestBatchRunningHealthWaitDoesNotSpendTransferBudget(t *testing.T) {
	for _, tc := range []struct {
		name      string
		unchanged bool
		stop      backupphase.Stop
		admission time.Duration
		transfer  time.Duration
	}{
		{"complete", false, backupphase.NoStop, 0, 0},
		{"unchanged", true, backupphase.NoStop, 0, 0},
		{"parent deploy", false, backupphase.DeployStop, 0, 0},
		{"parent cancel", false, backupphase.CallerStop, 0, 0},
		{"parent timeout", false, backupphase.TimeoutStop, 0, 0},
		{"spent admission", false, backupphase.TimeoutStop, 1100 * time.Millisecond, 0},
		{"remaining admission", false, backupphase.TimeoutStop, 400 * time.Millisecond, 700 * time.Millisecond},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, _, configs, transports := batchFixture(t)
			c, tr := configs[0], transports[0]
			if tc.unchanged {
				if _, err := push(t.Context(), c, tr); err != nil {
					t.Fatal(err)
				}
			}
			c.Timeout = "1s"
			work, report := t.TempDir(), filepath.Join(t.TempDir(), "report.json")
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithCancelCause(t.Context())
				defer cancel(nil)
				if tc.name == "parent timeout" {
					var stop context.CancelFunc
					ctx, stop = context.WithTimeout(ctx, 1500*time.Millisecond)
					defer stop()
				}
				release := make(chan struct{})
				callback := false
				admissionDelay, transferDelay := tc.admission, tc.transfer
				shared := &batchPreparation{
					work: work,
					space: func(string) (uint64, error) {
						if !callback && admissionDelay > 0 {
							time.Sleep(admissionDelay)
							admissionDelay = 0
						}
						if callback && transferDelay > 0 {
							time.Sleep(transferDelay)
							transferDelay = 0
						}
						return 1 << 40, nil
					},
					started: func() {
						callback = true
						if st := state(t, c); st.LastAttempt == nil || st.LastAttempt.State != "running" {
							t.Errorf("report reached before durable running attempt: %+v", st.LastAttempt)
						}
						if tc.stop == backupphase.DeployStop || tc.stop == backupphase.CallerStop {
							time.AfterFunc(1500*time.Millisecond, func() {
								cause := context.Canceled
								if tc.stop == backupphase.DeployStop {
									cause = backupphase.ErrCancelledByDeploy
								}
								cancel(cause)
							})
						}
						if err := writeBatchHealth(ctx, report, func(context.Context) error {
							<-release
							return nil
						}); !errors.Is(err, context.DeadlineExceeded) {
							t.Errorf("report did not consume its independent timeout: %v", err)
						}
					},
				}
				got, err := pushPrepared(ctx, c, tr, shared)
				close(release)
				synctest.Wait()
				if !callback || !shared.settled {
					t.Fatalf("missing running report or terminal ledger: %v, %v", callback, shared.settled)
				}
				st := state(t, c)
				switch tc.stop {
				case backupphase.NoStop:
					want := "complete"
					if tc.unchanged {
						want = "unchanged"
					}
					if err != nil || got.State != want || st.LastAttempt.State != want || st.LastSuccess == nil {
						t.Fatalf("optional report changed destination outcome: %+v, %v, %+v", got, err, st.LastAttempt)
					}
				case backupphase.DeployStop:
					if err != nil || got.State != backupphase.CancelledByDeploy || st.LastAttempt.State != backupphase.CancelledByDeploy {
						t.Fatalf("parent deploy masked by reporting wait: %+v, %v, %+v", got, err, st.LastAttempt)
					}
				default:
					if backupphase.RecordedStop(err) != tc.stop || st.LastAttempt.State != "failed" || st.LastSuccess != nil {
						t.Fatalf("parent stop lost: %+v, %v (stop %v), %+v", got, err, backupphase.RecordedStop(err), st.LastAttempt)
					}
				}
			})
		})
	}
}

// A parent with a slow stop hook models time spent detaching the
// destination timer before the independent running report starts.
type slowDetachParent struct {
	context.Context
	done    chan struct{}
	delayed atomic.Bool
}

func (p *slowDetachParent) Done() <-chan struct{} { return p.done }
func (p *slowDetachParent) AfterFunc(func()) func() bool {
	return func() bool {
		if !p.delayed.Swap(true) {
			time.Sleep(200 * time.Millisecond)
		}
		return true
	}
}

func TestBatchRunningHealthChargesTimerStop(t *testing.T) {
	_, _, configs, transports := batchFixture(t)
	c := configs[0]
	c.Timeout = "1s"
	work := t.TempDir()
	synctest.Test(t, func(t *testing.T) {
		parent := &slowDetachParent{Context: context.Background(), done: make(chan struct{})}
		reported, delayed := false, false
		shared := &batchPreparation{
			work:    work,
			started: func() { reported = true },
			space: func(string) (uint64, error) {
				if reported && !delayed {
					delayed = true
					time.Sleep(900 * time.Millisecond)
				}
				return 1 << 40, nil
			},
		}
		got, err := pushPrepared(parent, c, transports[0], shared)
		if !delayed || backupphase.RecordedStop(err) != backupphase.TimeoutStop {
			t.Fatalf("timer stop plus transfer exceeded one second: delayed=%v result=%+v err=%v", delayed, got, err)
		}
	})
}

func TestBatchRunningHealthExhaustionBeforeDeploy(t *testing.T) {
	_, _, configs, transports := batchFixture(t)
	c := configs[0]
	c.Timeout = "100ms"
	work := t.TempDir()
	synctest.Test(t, func(t *testing.T) {
		ctx, stop := context.WithCancelCause(t.Context())
		defer stop(nil)
		parent := &slowDetachParent{Context: ctx, done: make(chan struct{})}
		shared := &batchPreparation{
			work:  work,
			space: func(string) (uint64, error) { return 1 << 40, nil },
			started: func() {
				stop(backupphase.ErrCancelledByDeploy)
				close(parent.done)
			},
		}
		got, err := pushPrepared(parent, c, transports[0], shared)
		st := state(t, c)
		if parent.Err() == nil || backupphase.RecordedStop(err) != backupphase.TimeoutStop ||
			!shared.settled || st.LastAttempt == nil || st.LastAttempt.State != "failed" {
			t.Fatalf("later deploy masked timeout: %+v, %v, %+v", got, err, st.LastAttempt)
		}
	})
}
