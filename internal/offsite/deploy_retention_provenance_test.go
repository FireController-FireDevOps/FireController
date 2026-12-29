package offsite

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	"github.com/FireController-FireDevOps/FireController/internal/backupphase"
)

type cancelPublishedTransport struct {
	*memoryTransport
	cancel    context.CancelCauseFunc
	published bool
}

func (m *cancelPublishedTransport) put(ctx context.Context, source, name string) error {
	err := m.memoryTransport.put(ctx, source, name)
	if err == nil && strings.HasSuffix(name, "/latest.json") {
		m.published = true
	}
	return err
}
func (m *cancelPublishedTransport) read(ctx context.Context, name string) ([]byte, error) {
	body, err := m.memoryTransport.read(ctx, name)
	if err == nil && m.published && strings.HasSuffix(name, "/latest.json") {
		m.published = false
		if m.cancel != nil {
			m.cancel(backupphase.ErrCancelledByDeploy)
		}
	}
	return body, err
}

func TestOffsitePublishedDeployStopPreservesRetentionWarning(t *testing.T) {
	for _, batch := range []bool{false, true} {
		for _, prior := range []bool{false, true} {
			for _, stopped := range []bool{false, true} {
				t.Run(fmt.Sprintf("batch=%t/prior=%t/stopped=%t", batch, prior, stopped), func(t *testing.T) {
					f, b, cs, ts := batchFixture(t)
					c := cs[0]
					if !batch {
						c = f.c
					}
					c.Keep = 2
					m := &cancelPublishedTransport{memoryTransport: memory()}
					if _, err := push(t.Context(), c, m); err != nil {
						t.Fatal(err)
					}
					if prior {
						st := state(t, c)
						st.RetentionReason = "offsite_retention_failed"
						if err := writeJSON(filepath.Join(c.StateDir, "offsite.json"), st); err != nil {
							t.Fatal(err)
						}
					}
					latest := f.bundle(t)
					ctx, cancel := context.WithCancelCause(t.Context())
					defer cancel(nil)
					if stopped {
						m.cancel = cancel
					}
					if batch {
						cs[0], ts[0] = c, m
						_, err := pushBatch(ctx, b, cs, ts)
						if err != nil {
							t.Fatal(err)
						}
					} else if _, err := push(ctx, c, m); err != nil {
						t.Fatal(err)
					}
					got := state(t, c)
					wantState, warning := "complete", ""
					if stopped {
						wantState = backupphase.CancelledByDeploy
						if prior {
							warning = "offsite_retention_failed"
						}
						if context.Cause(ctx) != backupphase.ErrCancelledByDeploy {
							t.Fatal("publication cancellation hook not reached")
						}
					}
					if got.LastSuccess.ID != latest.ID || got.LastAttempt.State != wantState || got.LastAttempt.Reason != "" ||
						len(got.Owned) != 2 || got.Pending != nil ||
						got.RetentionReason != warning || m.deletes != 0 {
						t.Fatalf("publication or retention warning changed: %+v", got)
					}
				})
			}
		}
	}
}

// Develop checks the expired receipt and archive directly. A simultaneous
// deploy must never hide a failure or allow either object to be removed.
type stoppedRetentionRead struct {
	*memoryTransport
	target string
	cancel context.CancelCauseFunc
	err    error
}

func (m *stoppedRetentionRead) read(ctx context.Context, name string) ([]byte, error) {
	if name == m.target {
		m.cancel(backupphase.ErrCancelledByDeploy)
		return nil, m.err
	}
	return m.memoryTransport.read(ctx, name)
}

func (m *stoppedRetentionRead) get(ctx context.Context, name, dest string, limits ...int64) error {
	if name == m.target {
		m.cancel(backupphase.ErrCancelledByDeploy)
		return m.err
	}
	return m.memoryTransport.get(ctx, name, dest, limits...)
}

func TestOffsiteRetentionReadDuringDeploy(t *testing.T) {
	for _, object := range []string{"receipt.json", "archive.tar.gz"} {
		for _, tc := range []struct {
			name string
			err  error
			want string
		}{
			{"independent failure", failure("offsite_remote_conflict"), "offsite_remote_conflict"},
			{"missing", notFound, ""},
			{"caller stop", backupphase.CallerStop.With(failure("offsite_cancelled")), "offsite_cancelled"},
			{"timeout", backupphase.TimeoutStop.With(failure("offsite_cancelled")), "offsite_cancelled"},
		} {
			t.Run(object+"/"+tc.name, func(t *testing.T) {
				f := newFixture(t)
				old := f.bundle(t)
				m := memory()
				if _, err := push(t.Context(), f.c, m); err != nil {
					t.Fatal(err)
				}
				keeper := f.bundle(t)
				m.failDelete = true
				_, err := push(t.Context(), f.c, m)
				wantCode(t, err, "offsite_transport_failed")
				m.failDelete = false
				ctx, cancel := context.WithCancelCause(t.Context())
				defer cancel(nil)
				target := f.c.Remote + "/" + f.c.InstanceID + "/" + old.ID + "/" + object
				_, err = push(ctx, f.c, &stoppedRetentionRead{m, target, cancel, tc.err})
				st := state(t, f.c)
				if context.Cause(ctx) != backupphase.ErrCancelledByDeploy || m.deletes != 0 ||
					len(st.Owned) != 2 || st.LastSuccess.ID != keeper.ID || st.RetentionReason != "offsite_retention_failed" {
					t.Fatal("retention lost ownership, success or warning", err, st)
				}
				if tc.want == "" {
					if err != nil || st.LastAttempt.State != backupphase.CancelledByDeploy {
						t.Fatal("missing object hid deploy stop", err, st.LastAttempt)
					}
				} else {
					wantCode(t, err, tc.want)
					if st.LastAttempt.State != "failed" || st.LastAttempt.Reason != tc.want ||
						transferStop(ctx, err) != transferStop(ctx, tc.err) {
						t.Fatal("earlier failure changed during deployment", err, st.LastAttempt)
					}
				}
			})
		}
	}
}
