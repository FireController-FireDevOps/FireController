package reviewexec

import (
	"context"
	"testing"

	"github.com/FireController-FireDevOps/FireController/internal/settingsmodel"
)

// A hold on starting reviews that arrives while one is being prepared returns
// the request to the queue. Publishing the released attempt used to fail, which
// stopped the review supervisor and with it the whole service.
func TestDispatchHoldDuringPreparationKeepsTheRequest(t *testing.T) {
	for channel, setting := range map[string]string{"cli": settingsmodel.CLIDispatch, "hosted": settingsmodel.HostedDispatch} {
		t.Run(channel, func(t *testing.T) {
			f := newTurnFixture(t, channel, 2, 4)
			r := f.ask(t, 2)
			driver := &controlledDriver{prepare: func(context.Context, Operation, Configuration, Attempt) (Preparation, error) {
				holdDispatch(t, f.attemptFixture, setting)
				anchor := attemptAnchor(attemptProject, 2)
				anchor.ObservedAt = stamp()
				return Preparation{Anchor: anchor}, nil
			}}
			if err := f.e.processNext(t.Context(), map[string]Driver{"test-capability": driver}); err != nil {
				t.Fatal("the hold stopped the review supervisor", err)
			}
			if o := cliWaitRead(t, f.attemptFixture, r.ID); o.State != "queued" || o.AttemptID != "" || driver.calls.Load() != 0 {
				t.Fatal("the request did not go back to the queue", o)
			}
		})
	}
}
