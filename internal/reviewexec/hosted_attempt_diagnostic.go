package reviewexec

import (
	"context"
	"database/sql"
	"net/http"
	"strconv"

	"github.com/FireController-FireDevOps/FireController/internal/apiroutes"
	"github.com/FireController-FireDevOps/FireController/internal/core"
)

type hostedAttemptDiagnostic struct {
	AttemptID       string `json:"attempt_id"`
	PullNumber      int64  `json:"pull_number"`
	HeadSHA         string `json:"head_sha"`
	State           string `json:"state"`
	CheckState      string `json:"check_state,omitempty"`
	CheckObservedAt string `json:"check_observed_at,omitempty"`
}

// The browser reads only an exact retained attempt already selected by its
// archive view. Neither this handler nor the projection contacts the provider.
func (e *Engine) readHostedAttemptDiagnosticHTTP(w http.ResponseWriter, r *http.Request) {
	scope, err := apiroutes.Authorize(e.store, r)
	if err != nil {
		core.WriteError(w, err)
		return
	}
	if _, err = core.QueryKeys(r, "validation_failed"); err != nil {
		core.WriteError(w, err)
		return
	}
	number, err := strconv.ParseInt(r.PathValue("pull_number"), 10, 32)
	id := r.PathValue("attempt_id")
	if err != nil || number <= 0 || strconv.FormatInt(number, 10) != r.PathValue("pull_number") || !hostedObservationID(id, "review_attempt_") {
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
		if o.Channel != "hosted" || o.PullNumber != number {
			return core.Fail("not_found", "The Hosted review attempt is unavailable for this PR.", 404)
		}
		if !sha.MatchString(o.HeadSHA) {
			return adjudicationStorageError()
		}
		if o.AttemptID != id {
			var detachedNeverStarted bool
			if a.State == "held" {
				err := tx.QueryRowContext(ctx, `SELECT EXISTS(
 SELECT 1 FROM review_execution_transitions
 WHERE attempt_id=? AND revision=? AND state='held' AND reason='hosted_allowance_cooldown')`, a.ID, a.Revision).Scan(&detachedNeverStarted)
				if err != nil {
					return err
				}
			}
			if a.State == "held" && !detachedNeverStarted {
				_, unused, err := historicalSourceRetryOperation(ctx, tx, o, a)
				if err != nil && !isWaitUnavailable(err) {
					return err
				}
				if err == nil && !unused {
					var historical Operation
					historical, unused, err = historicalUnusedPreparationOperation(ctx, tx, o, a)
					if err != nil && !isWaitUnavailable(err) {
						return err
					}
					unused = unused && (historical.Reason == "pull_scheduling_paused" || historical.Reason == "automation_authorization_changed")
				}
				if err == nil && unused {
					// A retained Hosted observation also rules out claiming
					// that this exact attempt never started.
					var observed bool
					if err := tx.QueryRowContext(ctx, `SELECT EXISTS(
 SELECT 1 FROM review_hosted_observations WHERE attempt_id=?)`, a.ID).Scan(&observed); err != nil {
						return err
					}
					detachedNeverStarted = !observed
				}
			}
			if a.State == "cancelled" && o.Wait != nil && o.Wait.BaselineAttemptID != "" {
				err := validateUnqueriedRetryHistory(ctx, tx, o, a.ID, o.Wait.BaselineAttemptID)
				if err != nil && !isWaitUnavailable(err) {
					return err
				}
				detachedNeverStarted = err == nil
			}
			if !detachedNeverStarted {
				return core.Fail("not_found", "The Hosted review attempt is unavailable for this PR.", 404)
			}
			// A cooldown or proven unused retry did not start a review. Never project the
			// replacement attempt's state or observer onto the selected row.
			value = hostedAttemptDiagnostic{AttemptID: a.ID, PullNumber: number, HeadSHA: o.HeadSHA, State: "not_observed"}
			return nil
		}
		value = projectHostedAttemptDiagnostic(o, e.observerStatus(o))
		return nil
	})
	if err != nil {
		core.WriteError(w, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	core.WriteJSON(w, http.StatusOK, value)
}

func projectHostedAttemptDiagnostic(o Operation, observer *HostedObserverStatus) hostedAttemptDiagnostic {
	result := hostedAttemptDiagnostic{AttemptID: o.AttemptID, PullNumber: o.PullNumber, HeadSHA: o.HeadSHA, State: "not_observed"}
	switch {
	case o.State == "cancelled" && (o.Reason == "operator_abandoned_pending" || o.Reason == "restore_reconciled"):
		result.State = "abandoned_locally"
	case o.State == "cancelled" && o.Reason == "operator_verified_external_stop":
		result.State = "closed_by_administrator"
	case o.State == "uncertain" && o.Reason == "hosted_finished_inventory_unproven":
		result.State = "result_unavailable"
	case o.State == "active" || o.State == "uncertain":
		if observer != nil && observer.OriginalCheckObservedAt != "" && (observer.OriginalCheckState == "active_when_observed" || observer.OriginalCheckState == "check_finished") {
			result.State = "check_observed"
			result.CheckState = observer.OriginalCheckState
			result.CheckObservedAt = observer.OriginalCheckObservedAt
		}
	}
	return result
}
