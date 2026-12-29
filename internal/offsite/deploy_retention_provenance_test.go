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
