package reviewexec

import (
	"net/http"
	"strconv"
	"strings"

	"github.com/FireController-FireDevOps/FireController/internal/apiroutes"
	"github.com/FireController-FireDevOps/FireController/internal/core"
)

const reviewFixStatusHeader = "X-FC-Review-Fix-Status"

func roundProgressNumbers(r *http.Request) ([]int64, error) {
	if len(r.URL.RawQuery) > 4096 {
		return nil, invalid()
	}
	query, err := core.QueryKeys(r, "validation_failed", "pull_numbers", "view", "include_activity_evidence", "include_source_retry", "include_reply_wait", "include_queued_since", "include_deployment_draining", "include_hosted_cooldown", "include_chat_limit", "include_unreadable", "include_confirmed_start", "include_queue_place")
	if err != nil {
		return nil, err
	}
	if query.Has("include_activity_evidence") && (query.Get("include_activity_evidence") != "true" || query.Get("view") != "stages") {
		return nil, invalid()
	}
	if query.Has("include_source_retry") && (query.Get("include_source_retry") != "true" || query.Get("view") != "stages") {
		return nil, invalid()
	}
	if query.Has("include_reply_wait") && (query.Get("include_reply_wait") != "true" || query.Get("view") != "stages") {
		return nil, invalid()
	}
	if query.Has("include_queued_since") && (query.Get("include_queued_since") != "true" || query.Get("view") != "stages") {
		return nil, invalid()
	}
	if query.Has("include_deployment_draining") && (query.Get("include_deployment_draining") != "true" || query.Get("include_queued_since") != "true") {
		return nil, invalid()
	}
	if query.Has("include_hosted_cooldown") && (query.Get("include_hosted_cooldown") != "true" || query.Get("view") != "stages") {
		return nil, invalid()
	}
	if query.Has("include_chat_limit") && (query.Get("include_chat_limit") != "true" || query.Get("include_hosted_cooldown") != "true") {
		return nil, invalid()
	}
	if query.Has("include_unreadable") && (query.Get("include_unreadable") != "true" || query.Get("view") != "stages") {
		return nil, invalid()
	}
	if query.Has("include_confirmed_start") && (query.Get("include_confirmed_start") != "true" || query.Get("view") != "stages") {
		return nil, invalid()
	}
	if query.Has("include_queue_place") && (query.Get("include_queue_place") != "true" || query.Get("view") != "stages") {
		return nil, invalid()
	}
	if query.Has("view") && query.Get("view") != "stages" && !(query.Get("view") == "browser-v1" && len(query) == 2) {
		return nil, invalid()
	}
	raw := query.Get("pull_numbers")
	// One hundred int32 values and their separating commas need at most 1099 bytes.
	if raw == "" || len(raw) > 1099 {
		return nil, invalid()
	}
	values := strings.Split(raw, ",")
	if len(values) > 100 {
		return nil, invalid()
	}
	numbers := make([]int64, 0, len(values))
	for _, value := range values {
		number, err := strconv.ParseInt(value, 10, 32)
		if err != nil || strconv.FormatInt(number, 10) != value {
			return nil, invalid()
		}
		numbers = append(numbers, number)
	}
	if !validRoundProgressNumbers(numbers) {
		return nil, invalid()
	}
	return numbers, nil
}

func (e *Engine) readRoundProgressHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Add("Vary", operationWaitHeader)
	w.Header().Add("Vary", subagentFindingsHeader)
	w.Header().Add("Vary", reviewFixStatusHeader)
	w.Header().Add("Vary", reviewQueueDetailsHeader)
	scope, err := apiroutes.Authorize(e.store, r)
	if err != nil {
		core.WriteError(w, err)
		return
	}
	numbers, err := roundProgressNumbers(r)
	if err != nil {
		core.WriteError(w, err)
		return
	}
	query := r.URL.Query()
	// The private browser uses a single selector for the ten include_*
	// options below. Keep the explicit flags for earlier pages and agents.
	browser := query.Get("view") == "browser-v1"
	if browser && !scope.BrowserSession() {
		core.WriteError(w, invalid())
		return
	}
	stages := browser || query.Get("view") == "stages"
	include := func(field string) bool { return browser || query.Get("include_"+field) == "true" }
	queueDetailsVersion := r.Header.Get(reviewQueueDetailsHeader)
	// v3 adds the complete ahead_count to v2's queue details and lane hold.
	queueCount := stages && queueDetailsVersion == "v3"
	hostedLaneHold := stages && (queueDetailsVersion == "v2" || queueCount)
	queueDetails := stages && (queueDetailsVersion == "v1" || hostedLaneHold)
	progress, err := e.readRoundProgress(r.Context(), scope, numbers, roundProgressView{
		stages: stages, queuePriority: !queueDetails && r.Header.Get(operationWaitHeader) == "5", queueDetails: queueDetails, queueCount: queueCount,
		hostedLaneHold:     hostedLaneHold,
		activity:           include("activity_evidence"),
		sourceRetry:        include("source_retry"),
		replyWait:          include("reply_wait"),
		queuedSince:        include("queued_since"),
		deploymentDraining: include("deployment_draining"),
		hostedCooldown:     include("hosted_cooldown"),
		chatLimit:          include("chat_limit"),
		confirmedStart:     include("confirmed_start"),
		queuePlace:         include("queue_place"),
		unreadable:         include("unreadable"),
		fixes:              stages && (r.Header.Get(reviewFixStatusHeader) == "v1" || r.Header.Get(reviewFixStatusHeader) == "v2"),
		subagents:          stages && r.Header.Get(subagentFindingsHeader) == "1",
		incomingRoutes:     stages && r.Header.Get(reviewFixStatusHeader) == "v2",
	})
	if err != nil {
		core.WriteError(w, err)
		return
	}
	for i := range progress.Items {
		for j := range progress.Items[i].Channels {
			channel := &progress.Items[i].Channels[j]
			channel.Wait = operationWaitForResponse(channel.Wait, channel.Channel, r.Header.Get(operationWaitHeader))
		}
	}
	if browser {
		// Only the time of this read travels separately. Revalidate every
		// other field together, including waits, holds and partial results.
		w.Header().Set("X-FC-Evaluated-At", progress.EvaluatedAt)
		progress.EvaluatedAt = ""
		core.WriteViewJSON(w, r, progress)
		return
	}
	core.WriteJSON(w, http.StatusOK, progress)
}
