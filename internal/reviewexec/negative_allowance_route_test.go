package reviewexec

import (
	"context"
	"database/sql"
	"errors"
	"testing"

	"github.com/FireController-FireDevOps/FireController/internal/core"
)

func TestPendingIncomingRouteAllowsOnlyNegativeAllowanceRetention(t *testing.T) {
	for _, channel := range []string{"cli", "hosted"} {
		t.Run(channel, func(t *testing.T) {
			f, source, evidence := routeFixture(t, 1)
			setIncomingRouteReviewHold(t, f, true)
			adjudicationComplete(t, f, source)
			a := f.start(t, attemptProject, explicitOrderEnqueue(t, f, "retained-allowance-target", channel, false, 2))
			route := routeCreate(t, f, evidence, "retained-allowance-route", FindingRouteRequest{
				ExpectedRevision: adjudicationRevision(0), Finding: 0, TargetPullNumber: 4, Reason: "Existing incoming review work",
			})
			assertHeld := func(err error) {
				t.Helper()
				var e *core.Error
				if !errors.As(err, &e) || e.Code != "review_held" {
					t.Fatal("missing ordinary route hold", err)
				}
				details, _ := e.Details.(map[string]string)
				if details["reason"] != "routed_findings_pending" {
					t.Fatal("wrong hold reason", details)
				}
			}
			_, err := f.e.ExecutionContext(t.Context(), attemptProject, a.OperationID)
			assertHeld(err)
			if channel == "cli" {
				in := CLIAllowanceObservation{Anchor: explicitOrderAnchor(), ObservedAt: stamp(), Limit: 5,
					FullCapacityInMS: 12000, RollingWindowMS: 3600000, ChangedFiles: 2}
				if err := f.e.RecordCLIExhaustion(t.Context(), attemptProject, a.ID, a.Revision, in); err != nil {
					t.Fatal("could not retain exact zero observation", err)
				}
				stored, _ := cliAllowanceRead(t, f, a)
				if stored.Observation != in || stored.AttemptID != a.ID {
					t.Fatal("lost exact retained observation", stored)
				}
			} else {
				// Exercise the shared gate without constructing or contacting
				// a provider. RecordHostedCooldown uses this same branch.
				if err := f.store.BackgroundRead(t.Context(), func(ctx context.Context, tx *sql.Tx) error {
					op, err := readOperation(ctx, tx, attemptProject, a.OperationID)
					if err != nil {
						return err
					}
					_, err = f.e.executionContext(ctx, tx, op, true)
					return err
				}); err != nil {
					t.Fatal("could not validate retained Hosted cooldown context", err)
				}
			}
			_, err = f.e.ExecutionContext(t.Context(), attemptProject, a.OperationID)
			assertHeld(err)
			if got := routeRead(t, f, route.ID).Route; got.Revision != 1 || got.FixSHA != "" {
				t.Fatal("retention changed original route evidence", got)
			}
		})
	}
}
