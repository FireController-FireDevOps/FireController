package reviewexec

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/FireController-FireDevOps/FireController/internal/reviewprovider"
)

func runRouteSetup(t *testing.T) (*attemptFixture, string) {
	t.Helper()
	f, source, sourceID := routeFixture(t, 1)
	adjudicationComplete(t, f, source)
	routePolicyReceiver(t, f, sourceID)
	if _, err := f.store.DB().Exec(`INSERT INTO workers(project_id,id,name) VALUES(?,'selection-worker','Selector')`, attemptProject); err != nil {
		t.Fatal(err)
	}
	return f, sourceID
}

func runRouteQueue(t *testing.T, f *attemptFixture, queue []int64) {
	t.Helper()
	revision := int64(2)
	if err := f.store.DB().QueryRow(`SELECT MAX(revision) FROM review_execution_config WHERE project_id=?`, attemptProject).Scan(&revision); err != nil {
		t.Fatal(err)
	}
	if _, err := f.e.Configure(t.Context(), f.scope(t, attemptProject, f.admin, true), fmt.Sprintf("selection-route-queue-%d", revision), Configuration{ExpectedRevision: &revision, CapabilityID: "test-capability", Mode: "independent", Queue: queue, Channels: []string{"cli", "hosted"}}); err != nil {
		t.Fatal(err)
	}
}

func explicitlyHoldIncomingSelectionRoutes(t *testing.T, f *attemptFixture) {
	t.Helper()
	admin := f.scope(t, attemptProject, f.admin, true)
	current, err := f.e.ReadPolicy(t.Context(), admin)
	if err != nil {
		t.Fatal(err)
	}
	input := policyInput(current.Revision)
	hold := true
	input.BlockReviewsOnIncomingFindings = &hold
	policyConfigure(t, f, admin, "incoming-selection-explicitly-held", input)
}

func TestRunSelectionReceivingRoutesHoldCoveredOrClosedFront(t *testing.T) {
	for _, closed := range []bool{false, true} {
		t.Run(map[bool]string{false: "covered", true: "closed"}[closed], func(t *testing.T) {
			f, sourceID := runRouteSetup(t)
			explicitlyHoldIncomingSelectionRoutes(t, f)
			route := routeCreate(t, f, sourceID, "incoming-selection-route", routeRequest(0, 0, 4))
			// The routed source is outside the selected queue. Its receiving
			// obligation still belongs to the covered/finished front.
			runRouteQueue(t, f, []int64{4})
			if closed {
				revision := int64(0)
				if _, err := f.e.ConfigureRoundControl(t.Context(), f.scope(t, attemptProject, f.admin, true), "close-receiver", 4, "cli", RoundControlRequest{ExpectedRevision: &revision, Action: "close"}); err != nil {
					t.Fatal(err)
				}
			}
			for i, key := range []string{"route-undecided", "route-accepted"} {
				if i == 1 {
					routeDecision(t, f, route.ID, "accept-receiving-route", 1, "accepted")
				}
				r, _ := selectionEnqueue(t, f, key, "cli", nil)
				reader := &refreshTestReader{}
				selectionNext(t, f, reader)
				got := selectionRead(t, f, r.ID)
				if got.State != "held" || got.Reason != "routed_findings_pending" || got.OperationID != "" || reader.calls.Load() != 2 {
					t.Fatal("receiving obligation was skipped", got, reader.calls.Load())
				}
			}
			routeFix(t, f, route.ID, "receiving-route-fixed", 2, "", strings.Repeat("d", 40))
			// Once the target's own route is fixed, include independent later work.
			runRouteQueue(t, f, []int64{4, 6})
			r, _ := selectionEnqueue(t, f, "after-receiving-fix", "cli", nil)
			reader := &refreshTestReader{}
			selectionNext(t, f, reader)
			got := selectionRead(t, f, r.ID)
			if got.State != "selected" || got.OperationID == "" {
				t.Fatal("fixed receiving obligation still blocked", got)
			}
			op, err := f.e.ReadOperation(t.Context(), selectionScope(t, f, attemptProject, f.writer, "read"), got.OperationID)
			if err != nil || op.PullNumber != 6 || reader.calls.Load() != 4 {
				t.Fatal("did not advance exactly to suffix", op, err, reader.calls.Load())
			}
		})
	}
}

func TestRunSelectionReceivingRouteArrivingDuringSourcePreventsChild(t *testing.T) {
	f, sourceID := runRouteSetup(t)
	explicitlyHoldIncomingSelectionRoutes(t, f)
	runRouteQueue(t, f, []int64{2, 4, 6})
	r, _ := selectionEnqueue(t, f, "late-receiving-route", "cli", nil)
	reader := &refreshTestReader{pull: func(_ context.Context, _ string, n int64) (reviewprovider.Pull, error) {
		p := reviewprovider.Pull{Number: n, RepositoryID: 801, State: "open", HeadSHA: strings.Repeat("a", 40), BaseSHA: strings.Repeat("b", 40), BaseRef: "main", ChangedFiles: 1}
		if n == 2 {
			p.State, p.Merged = "closed", true
		}
		return p, nil
	}}
	var before int
	if err := f.store.DB().QueryRow(`SELECT count(*) FROM review_operations`).Scan(&before); err != nil {
		t.Fatal(err)
	}
	if worked, err := runNextWithSourceMutation(t, f, reader, 6, func() {
		routeCreate(t, f, sourceID, "late-route-write", routeRequest(0, 0, 6))
	}); err != nil || !worked {
		t.Fatal(worked, err)
	}
	got := selectionRead(t, f, r.ID)
	var after int
	if err := f.store.DB().QueryRow(`SELECT count(*) FROM review_operations`).Scan(&after); err != nil {
		t.Fatal(err)
	}
	if got.State != "held" || got.Reason != "routed_findings_pending" || got.OperationID != "" || after != before || reader.calls.Load() != 5 {
		t.Fatal("final selection transaction missed incoming route", got, before, after, reader.calls.Load())
	}
}

func TestIncomingRouteAfterEnqueueHoldsOnlyThatOperation(t *testing.T) {
	f, source, sourceID := routeFixture(t, 1)
	adjudicationComplete(t, f, source)
	admin := f.scope(t, attemptProject, f.admin, true)
	scope := f.scope(t, attemptProject, f.writer, false)
	policy, err := f.e.ReadPolicy(t.Context(), admin)
	if err != nil {
		t.Fatal(err)
	}
	input := policyInput(policy.Revision)
	block := true
	input.BlockReviewsOnIncomingFindings = &block
	policyConfigure(t, f, admin, "hold-late-incoming-policy", input)

	first := f.enqueue(t, attemptProject, "queued-before-incoming", "cli", 4, 2)
	next := f.enqueue(t, attemptProject, "queued-neighbor", "cli", 6, 2)
	route := routeRequest(0, 0, 4)
	route.Reason = "Review finding belongs with the receiving PR"
	routeCreate(t, f, sourceID, "route-after-enqueue", route)

	driver := &controlledDriver{}
	if err := f.e.processNext(t.Context(), map[string]Driver{"test-capability": driver}); err != nil {
		t.Fatal("expected a local hold, not a scheduler failure:", err)
	}
	held, err := f.e.ReadOperation(t.Context(), scope, first.ID)
	if err != nil || held.State != "held" || held.Reason != "routed_findings_pending" || held.AttemptID != "" {
		t.Fatalf("late route did not hold only its original queued operation: %+v %v", held, err)
	}
	neighbor, err := f.e.ReadOperation(t.Context(), scope, next.ID)
	if err != nil {
		t.Fatal(err)
	}
	if neighbor.AttemptID == "" {
		f.start(t, attemptProject, next)
	}
}

func TestRunSelectionUsesConfiguredIncomingRouteDefault(t *testing.T) {
	for _, tc := range []struct {
		name string
		hold *bool
	}{
		{name: "omitted"},
		{name: "explicit false", hold: new(bool)},
		{name: "explicit true", hold: func() *bool { v := true; return &v }()},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, sourceID := runRouteSetup(t)
			admin := f.scope(t, attemptProject, f.admin, true)
			current, err := f.e.ReadPolicy(t.Context(), admin)
			if err != nil {
				t.Fatal(err)
			}
			input := policyInput(current.Revision)
			input.BlockReviewsOnIncomingFindings = tc.hold
			policyConfigure(t, f, admin, "incoming-selection-policy", input)

			runRouteQueue(t, f, []int64{6})
			routeCreate(t, f, sourceID, "incoming-selection-route", routeRequest(0, 0, 6))
			r, _ := selectionEnqueue(t, f, "incoming-selection", "cli", nil)
			selectionNext(t, f, &refreshTestReader{})
			got := selectionRead(t, f, r.ID)
			if tc.hold != nil && *tc.hold {
				if got.State != "held" || got.Reason != "routed_findings_pending" || got.OperationID != "" {
					t.Fatal("explicit hold was not applied", got)
				}
				return
			}
			if got.State != "selected" || got.OperationID == "" {
				t.Fatal("configured non-blocking policy did not select", got)
			}
			op, err := f.e.ReadOperation(t.Context(), selectionScope(t, f, attemptProject, f.writer, "read"), got.OperationID)
			if err != nil || op.PullNumber != 6 {
				t.Fatal("did not select the exact receiving pull", op, err)
			}
		})
	}
}

func TestSupervisorIncomingRouteDuringPrepareRemainsHeld(t *testing.T) {
	f, source, sourceID := routeFixture(t, 1)
	adjudicationComplete(t, f, source)
	admin := f.scope(t, attemptProject, f.admin, true)
	scope := f.scope(t, attemptProject, f.writer, false)
	policy, err := f.e.ReadPolicy(t.Context(), admin)
	if err != nil {
		t.Fatal(err)
	}
	input := policyInput(policy.Revision)
	block := true
	input.BlockReviewsOnIncomingFindings = &block
	policyConfigure(t, f, admin, "hold-incoming-before-admit", input)
	request := f.enqueue(t, attemptProject, "request-before-incoming", "cli", 4, 2)
	driver := &controlledDriver{prepare: func(_ context.Context, o Operation, _ Configuration, _ Attempt) (Preparation, error) {
		route := routeRequest(0, 0, 4)
		route.Reason = "Review finding belongs with the receiving PR"
		routeCreate(t, f, sourceID, "route-during-preparation", route)
		return Preparation{Anchor: attemptAnchor(o.ProjectID, o.PullNumber)}, nil
	}}
	if err := f.e.processNext(t.Context(), map[string]Driver{"test-capability": driver}); err != nil {
		t.Fatal(err)
	}
	held, err := f.e.ReadOperation(t.Context(), scope, request.ID)
	if err != nil || held.State != "held" || held.Reason != "routed_findings_pending" || held.AttemptID == "" ||
		driver.prepares.Load() != 1 || driver.calls.Load() != 0 ||
		attemptCount(t, f.store, `SELECT count(*) FROM review_execution_reservations`) != 0 {
		t.Fatalf("incoming route did not hold the prepared attempt before dispatch: %+v / %v", held, err)
	}
}
