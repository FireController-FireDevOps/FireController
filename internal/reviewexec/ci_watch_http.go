package reviewexec

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strconv"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/apiroutes"
	"github.com/FireController-FireDevOps/FireController/internal/core"
	"github.com/FireController-FireDevOps/FireController/internal/reviewprovider"
	"github.com/FireController-FireDevOps/FireController/internal/strictjson"
)

func (e *Engine) registerCIWatchHTTP(mux apiroutes.Registrar) {
	apiroutes.Client(mux).HandleFunc("POST /api/v1/projects/{project_id}/reviews/ci/watch", e.ciWatchHTTP)
}

func (e *Engine) ciWatchHTTP(w http.ResponseWriter, r *http.Request) {
	started := time.Now()
	w.Header().Add("Vary", "Prefer")
	w.Header().Add("Vary", "X-FC-CI-Watch")
	w.Header().Add("Vary", "X-FC-CI-Workflow-Details")
	w.Header().Add("Vary", "X-FC-CI-Failed-Tests")
	w.Header().Add("Vary", incomingRoutesHeader)
	w.Header().Add("Vary", hostedRunningHeader)
	w.Header().Add("Vary", subagentFindingsHeader)
	w.Header().Add("Vary", ownPendingFixesHeader)
	w.Header().Add("Vary", ownUndecidedFindingsHeader)
	watchVersion := r.Header.Get("X-FC-CI-Watch")
	changeAware := len(r.Header.Values("X-FC-CI-Watch")) == 1 && (watchVersion == "change-v1" || watchVersion == "change-v2" || watchVersion == "change-v3")
	workflowVersion := r.Header.Get("X-FC-CI-Workflow-Details")
	mainJobAware := changeAware && watchVersion == "change-v3" && len(r.Header.Values("X-FC-CI-Workflow-Details")) == 1 && workflowVersion == "4"
	headAttention := changeAware && (watchVersion == "change-v2" || watchVersion == "change-v3") && len(r.Header.Values("X-FC-CI-Workflow-Details")) == 1 && (workflowVersion == "2" || workflowVersion == "3" || mainJobAware)
	wait, err := operationPreference(r, 300)
	if err != nil {
		core.WriteError(w, err)
		return
	}
	// The HTTP server's socket deadlines do not bound database connection
	// acquisition during authentication. Include that read in the selected
	// wait plus its existing response allowance, respecting caller cancellation.
	// Authentication can outlast the server's ordinary write timeout. Reserve
	// five further seconds to write its refusal after the bounded read expires.
	if err = operationResponseDeadlineAt(w, started.Add(time.Duration(wait+10)*time.Second)); err != nil {
		core.WriteError(w, err)
		return
	}
	waitCtx, cleanupWait := e.resultWaitContext(r.Context())
	defer cleanupWait()
	ctx, cancel := context.WithDeadline(waitCtx, started.Add(time.Duration(wait+5)*time.Second))
	defer cancel()
	r = r.WithContext(ctx)
	scope, err := apiroutes.Authorize(e.store, r)
	if err != nil {
		var failure *core.Error
		if errors.Is(context.Cause(ctx), errResultWaitLifetime) && errors.As(err, &failure) && failure.Code == "overloaded" {
			err = resultWaitCanceled(ctx, "The CI watch was canceled before authentication completed.")
		}
		core.WriteError(w, ciWatchRefusal(err, "ci_watch_scope_read"))
		return
	}
	if _, err = core.QueryKeys(r, "validation_failed"); err != nil {
		core.WriteError(w, err)
		return
	}
	var input struct {
		Targets []struct {
			PullNumber          int64           `json:"pull_number"`
			HeadSHA             json.RawMessage `json:"head_sha"`
			ResolveHead         json.RawMessage `json:"resolve_head,omitempty"`
			BaseSHA             json.RawMessage `json:"base_sha,omitempty"`
			AfterObservationKey json.RawMessage `json:"after_observation_key,omitempty"`
			MainJob             json.RawMessage `json:"main_job,omitempty"`
			FailureWorkflowIDs  json.RawMessage `json:"failure_workflow_ids,omitempty"`
		} `json:"targets"`
	}
	if err = readCIWatchBody(w, r, &input); err != nil {
		if errors.Is(context.Cause(ctx), errResultWaitLifetime) {
			err = resultWaitCanceled(ctx, "The CI watch was canceled while reading the request body.")
		}
		core.WriteError(w, err)
		return
	}
	targets := make([]CIWatchTarget, 0, len(input.Targets))
	for _, value := range input.Targets {
		head := ""
		if len(value.HeadSHA) > 0 && (json.Unmarshal(value.HeadSHA, &head) != nil || head == "") {
			core.WriteError(w, invalid())
			return
		}
		if head == "" && string(value.ResolveHead) != "true" || head != "" && len(value.ResolveHead) > 0 {
			core.WriteError(w, invalid())
			return
		}
		base := ""
		if len(value.BaseSHA) > 0 && (json.Unmarshal(value.BaseSHA, &base) != nil || string(value.BaseSHA) == "null" || base == "") {
			core.WriteError(w, invalid())
			return
		}
		after := ""
		if len(value.AfterObservationKey) > 0 && (!changeAware || json.Unmarshal(value.AfterObservationKey, &after) != nil || string(value.AfterObservationKey) == "null" || after == "") {
			core.WriteError(w, invalid())
			return
		}
		var workflows []int64
		if len(value.FailureWorkflowIDs) > 0 && (!changeAware || json.Unmarshal(value.FailureWorkflowIDs, &workflows) != nil || workflows == nil || len(workflows) == 0) {
			core.WriteError(w, invalid())
			return
		}
		var mainJob *ciWatchMainJobRequest
		if len(value.MainJob) > 0 {
			var selected struct {
				WorkflowID    int64           `json:"workflow_id"`
				Name          string          `json:"name"`
				ReturnOnStart json.RawMessage `json:"return_on_start,omitempty"`
			}
			if !mainJobAware || strictjson.Decode(value.MainJob, &selected) != nil {
				core.WriteError(w, invalid())
				return
			}
			mainJob = &ciWatchMainJobRequest{CIMainJobSelector: reviewprovider.CIMainJobSelector{WorkflowID: selected.WorkflowID, Name: selected.Name}}
			if len(selected.ReturnOnStart) > 0 && (string(selected.ReturnOnStart) == "null" || json.Unmarshal(selected.ReturnOnStart, &mainJob.ReturnOnStart) != nil) {
				core.WriteError(w, invalid())
				return
			}
		}
		targets = append(targets, CIWatchTarget{MainJobRequest: mainJob, IncludeFailedTests: len(input.Targets) == 1 && len(r.Header.Values("X-FC-CI-Failed-Tests")) == 1 && r.Header.Get("X-FC-CI-Failed-Tests") == "1", IncludeFailedJobs: len(r.Header.Values("X-FC-CI-Failed-Jobs")) == 1 && r.Header.Get("X-FC-CI-Failed-Jobs") == "1", AllowPassedRearm: changeAware && watchVersion == "change-v3", PullNumber: value.PullNumber, HeadSHA: head, BaseSHA: base, AfterObservationKey: after, FailureWorkflowIDs: workflows, AllowHeadAttention: headAttention && len(workflows) > 0, AllowHistoricalAttention: headAttention && watchVersion == "change-v3" && (workflowVersion == "3" || mainJobAware) && len(workflows) > 0})
	}
	if !validCIWatchTargets(targets) {
		core.WriteError(w, invalid())
		return
	}
	responseStarted := started
	writeAllowance := 10
	if wait == 0 {
		// Immediate reads retain their ordinary response-write allowance.
		responseStarted = time.Now()
		writeAllowance = 5
	}
	if err = operationResponseDeadlineAt(w, responseStarted.Add(time.Duration(wait+writeAllowance)*time.Second)); err != nil {
		core.WriteError(w, err)
		return
	}
	w.Header().Set("Preference-Applied", "wait="+strconv.Itoa(wait))
	project := func(result CIWatchResult) CIWatchResult {
		if !changeAware {
			for i := range result.Targets {
				result.Targets[i].ObservationKey = ""
				result.Targets[i].WaitingForChange = false
			}
		}
		if !changeAware || watchVersion != "change-v2" && watchVersion != "change-v3" {
			for i := range result.Targets {
				result.Targets[i].MergeBaseMismatch = nil
			}
		}
		if len(r.Header.Values("X-FC-CI-Workflow-Details")) != 1 || workflowVersion != "1" && workflowVersion != "2" && workflowVersion != "3" && !mainJobAware {
			for i := range result.Targets {
				result.Targets[i].WorkflowObservations = nil
			}
		}
		return result
	}
	result, err := e.watchCIFromProjected(r.Context(), scope, targets, wait, started, project)
	if wait > 0 {
		e.settleCIWaits(r.Context(), scope, targets, result, started)
	}
	if err != nil {
		core.WriteError(w, err)
		return
	}
	e.labelFailuresWithoutChange(r, scope, result.Targets)
	if incomingRoutesRequested(r) {
		numbers := make([]int64, 0, len(result.Targets))
		for _, item := range result.Targets {
			numbers = append(numbers, item.PullNumber)
		}
		counts := e.readIncomingRouteAttention(r.Context(), scope, numbers)
		for i := range result.Targets {
			result.Targets[i].IncomingRoutesPending = counts[result.Targets[i].PullNumber]
		}
	}
	if hostedRunningRequested(r) {
		numbers := make([]int64, 0, len(result.Targets))
		for _, item := range result.Targets {
			numbers = append(numbers, item.PullNumber)
		}
		running := e.readHostedRunning(r.Context(), scope, numbers)
		for i := range result.Targets {
			result.Targets[i].HostedReviewRunning = running[result.Targets[i].PullNumber]
		}
	}
	if view := ownFindingAttentionRequested(r); view.fixes || view.undecided {
		numbers := make([]int64, 0, len(result.Targets))
		for _, item := range result.Targets {
			numbers = append(numbers, item.PullNumber)
		}
		fixes, undecided := e.readOwnFindingAttention(r.Context(), scope, numbers, r.Header.Get(subagentFindingsHeader) == "1")
		for i := range result.Targets {
			n := result.Targets[i].PullNumber
			if view.fixes {
				result.Targets[i].OwnPendingFixes, result.Targets[i].OwnPendingFixItems = fixes[n].count, fixes[n].items
			}
			if view.undecided {
				result.Targets[i].OwnUndecidedFindings, result.Targets[i].OwnUndecidedItems = undecided[n].count, undecided[n].items
			}
		}
	}
	if mergeGateHoldRequested(r) {
		pulls := map[int64]gateHoldPull{}
		for _, item := range result.Targets {
			if slices.ContainsFunc(item.Checks, func(c SourceCIContext) bool { return gateUnsettled(c.Context, c.State) }) {
				pulls[item.PullNumber] = gateHoldPull{head: item.ObservedHeadSHA, base: item.BaseRef, delivery: item.GateRef}
			}
		}
		holds := e.readMergeGateHolds(r.Context(), scope, pulls)
		for i := range result.Targets {
			result.Targets[i].MergeGateHold = holds[result.Targets[i].PullNumber]
		}
	}
	if changeAware && watchVersion == "change-v3" {
		w.Header().Set("X-FC-CI-Watch", "change-v3")
	}
	if mainJobAware {
		w.Header().Set("X-FC-CI-Workflow-Details", "4")
	}
	core.WriteJSON(w, http.StatusOK, result)
}

func readCIWatchBody(w http.ResponseWriter, r *http.Request, input any) error {
	// A server-side socket read can outlive the watch context. Interrupt
	// a stalled upload on cancellation without extending the server's deadline.
	interrupted := make(chan struct{})
	stop := context.AfterFunc(r.Context(), func() {
		defer close(interrupted)
		_ = http.NewResponseController(w).SetReadDeadline(time.Now())
	})
	err := core.ReadJSON(w, r, input)
	if !stop() {
		// Finish the deadline update before the handler can release the connection.
		<-interrupted
	}
	return err
}
