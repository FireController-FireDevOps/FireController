package reviewexec

import (
	"context"
	"database/sql"
	"net/http"
	"strconv"

	"github.com/FireController-FireDevOps/FireController/internal/apiroutes"
	"github.com/FireController-FireDevOps/FireController/internal/core"
)

const hostedAttemptDiagnosticRoute = "GET /api/v1/projects/{project_id}/reviews/pulls/{number}/hosted-attempt/{attempt_id}"

type hostedAttemptDiagnostic struct {
	AttemptID  string `json:"attempt_id"`
	PullNumber int64  `json:"pull_number"`
	HeadSHA    string `json:"head_sha"`
	State      string `json:"state"`
	ObservedAt string `json:"observed_at,omitempty"`
}

// Read only the original exact attempt. Detached rows cannot borrow their
// replacement's operation state, observer, or provider identity.
func (e *Engine) readHostedAttemptDiagnosticHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	scope, err := apiroutes.Authorize(e.store, r)
	if err != nil {
		core.WriteError(w, err)
		return
	}
	if _, err = core.QueryKeys(r, "validation_failed"); err != nil {
		core.WriteError(w, err)
		return
	}
	number, err := strconv.ParseInt(r.PathValue("number"), 10, 32)
	id := r.PathValue("attempt_id")
	if err != nil || number <= 0 || strconv.FormatInt(number, 10) != r.PathValue("number") || !hostedObservationID(id, "review_attempt_") {
		core.WriteError(w, invalid())
		return
	}
	var value hostedAttemptDiagnostic
	err = e.store.Read(r.Context(), scope, func(ctx context.Context, tx *sql.Tx) error {
		a, err := readAttempt(ctx, tx, scope.ProjectID, id)
		if err != nil {
			return err
		}
		o, err := readOperation(ctx, tx, scope.ProjectID, a.OperationID)
		if err != nil {
			return err
		}
		if o.Channel != "hosted" || o.PullNumber != number || a.Anchor == nil || a.Anchor.PullNumber != number || !sha.MatchString(a.Anchor.CandidateSHA) {
			return core.Fail("not_found", "The stored Hosted attempt is unavailable for this PR.", 404)
		}
		value = hostedAttemptDiagnostic{AttemptID: a.ID, PullNumber: number, HeadSHA: a.Anchor.CandidateSHA, State: "not_observed"}
		if o.AttemptID != a.ID || o.HeadSHA != value.HeadSHA {
			return nil
		}
		switch {
		case o.State == "cancelled" && (o.Reason == "operator_abandoned_pending" || o.Reason == "restore_reconciled"):
			value.State = "abandoned_locally"
		case o.State == "cancelled" && o.Reason == "operator_verified_external_stop":
			value.State = "closed_by_administrator"
		case o.State == "uncertain" && o.Reason == "hosted_finished_inventory_unproven":
			value.State = "result_unavailable"
		case (o.State == "active" || o.State == "uncertain") && activityTrigger(a.ExternalID):
			value.State = "check_evidence_unavailable"
			activity, err := readAttemptActivity(ctx, tx, o, a.ExternalID)
			if err != nil {
				return err
			}
			// The first retained check observation has its own clock. Later
			// completion fields and a progress comment do not establish when
			// the original check's terminal state was observed.
			if activity != nil && activity.Kind == "hosted_check_observed" && activity.CheckRunID > 0 &&
				activity.CheckFinishedAt == "" && !activity.CheckStopped && activity.EndedWithoutResultAt == "" {
				value.State, value.ObservedAt = "check_observed", activity.ObservedAt
			}
		}
		return nil
	})
	if err != nil {
		core.WriteError(w, err)
		return
	}
	core.WriteJSON(w, http.StatusOK, value)
}
