package offsite

import (
	"context"
	"errors"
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
						len(got.Owned) != 2 || got.Pending != nil || got.ReceiptRetirement != nil ||
						got.RetentionReason != warning || m.deletes != 0 {
						t.Fatalf("publication or retention warning changed: %+v", got)
					}
				})
			}
		}
	}
}

type cancellationAbsenceTransport struct {
	*memoryTransport
	probe func(string) (bool, error)
	calls []string
}

func (m *cancellationAbsenceTransport) archiveAbsent(_ context.Context, _ string) (bool, error) {
	m.calls = append(m.calls, "archive")
	return m.probe("archive")
}
func (m *cancellationAbsenceTransport) receiptAbsent(_ context.Context, _ string) (bool, error) {
	m.calls = append(m.calls, "receipt")
	return m.probe("receipt")
}

func TestOffsiteAbsenceProbePreservesFailureDuringDeploy(t *testing.T) {
	hard := failure("offsite_remote_conflict")
	for _, boundary := range []struct {
		name, at string
		legacy   bool
	}{
		{"legacy receipt", "receipt", true},
		{"legacy archive", "archive", true},
		{"prune archive", "archive", false},
		{"admitted receipt", "receipt", false},
	} {
		for _, tc := range []struct {
			name string
			err  error
			hard bool
		}{
			{"hard", hard, true},
			{"mixed", fmt.Errorf("probe: %w", errors.Join(context.Canceled, hard)), true},
			{"cancel-only", context.Canceled, false},
			{"nil", nil, false},
			{"notFound", notFound, false},
		} {
			t.Run(boundary.name+"/"+tc.name, func(t *testing.T) {
				f := newFixture(t)
				ctx, cancel := context.WithCancelCause(t.Context())
				defer cancel(nil)
				m := &cancellationAbsenceTransport{memoryTransport: memory()}
				m.probe = func(kind string) (bool, error) {
					if kind != boundary.at {
						return true, nil
					}
					cancel(backupphase.ErrCancelledByDeploy)
					return true, tc.err
				}
				s, err := openSession(f.c, m)
				if err != nil {
					t.Fatal(err)
				}
				defer s.close()
				r := Receipt{Version: 1, ID: "backup_" + strings.Repeat("b", 32), InstanceID: f.c.InstanceID}
				s.state.Owned = []Receipt{r}
				if !boundary.legacy {
					s.state.ReceiptRetirement = &r
				}
				var done bool
				if boundary.legacy {
					done, err = s.reconcileAbsentRetirement(ctx, r, 0)
				} else {
					done, err = s.pruneAbsentArchive(ctx, r, 0)
				}
				if context.Cause(ctx) != backupphase.ErrCancelledByDeploy || done || len(s.state.Owned) != 1 || m.deletes != 0 {
					t.Fatal("probe/ownership boundary not reached", done, err, m.calls)
				}
				if tc.hard {
					if !errors.Is(err, hard) || deployInterrupted(ctx, err) {
						t.Fatalf("hard probe lost: %v", err)
					}
				} else if !deployInterrupted(ctx, err) {
					t.Fatalf("pure deploy stop lost: %v", err)
				}
			})
		}
	}
}

func TestOffsiteProbeEarlierStopIsNotReclassifiedByDeploy(t *testing.T) {
	ctx, cancel := context.WithCancelCause(t.Context())
	cancel(backupphase.ErrCancelledByDeploy)
	for _, stop := range []backupphase.Stop{backupphase.CallerStop, backupphase.TimeoutStop} {
		err := absenceProbeError(ctx, stop.With(failure("offsite_cancelled")))
		if got := transferStop(ctx, err); got != stop {
			t.Fatalf("earlier stop %v changed to %v", stop, got)
		}
	}
}

func TestOffsiteFailedAbsenceProbeRetainsIndependentAttemptStatus(t *testing.T) {
	f := newFixture(t)
	f.c.Keep = 2
	first := f.bundle(t)
	m := &cancellationAbsenceTransport{memoryTransport: memory()}
	if _, err := push(t.Context(), f.c, m); err != nil {
		t.Fatal(err)
	}
	newest := f.bundle(t)
	if _, err := push(t.Context(), f.c, m); err != nil {
		t.Fatal(err)
	}
	st := state(t, f.c)
	for _, r := range st.Owned {
		if r.ID == first.ID {
			st.ReceiptRetirement = &r
		}
	}
	if st.ReceiptRetirement == nil {
		t.Fatal("missing retained candidate")
	}
	if err := writeJSON(filepath.Join(f.c.StateDir, "offsite.json"), st); err != nil {
		t.Fatal(err)
	}
	f.c.Keep = 1
	ctx, cancel := context.WithCancelCause(t.Context())
	defer cancel(nil)
	m.probe = func(kind string) (bool, error) {
		if kind != "archive" {
			t.Fatal("unexpected probe", kind)
		}
		cancel(backupphase.ErrCancelledByDeploy)
		return false, failure("offsite_remote_conflict")
	}
	_, err := push(ctx, f.c, m)
	wantCode(t, err, "offsite_remote_conflict")
	got := state(t, f.c)
	if got.LastAttempt.State != "failed" || got.LastAttempt.Reason != "offsite_remote_conflict" ||
		got.RetentionReason != "offsite_retention_failed" || got.LastSuccess.ID != newest.ID ||
		len(got.Owned) != 2 || got.ReceiptRetirement == nil || *got.ReceiptRetirement != *st.ReceiptRetirement ||
		m.deletes != 0 || len(m.calls) != 1 {
		t.Fatal("independent failure or retirement custody lost", got, m.calls)
	}
}
