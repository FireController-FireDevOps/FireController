package jobs

import (
	"encoding/json"
	"net/http"
	"strings"

	"github.com/FireController-FireDevOps/FireController/internal/core"
	"github.com/FireController-FireDevOps/FireController/internal/jobblocker"
)

func jobHistoryUnavailable() error {
	return core.Fail("storage_unavailable", "Stored job history is unavailable.", http.StatusInternalServerError)
}

// Native snapshots before unified progress legitimately omit progress. Validate
// both supported shapes without changing their retained representation.
// A normal history read also has an absolute response ceiling, independent
// of the additional allowance used to verify an opaque retained project ID.
const boundedHistoryReadState = `CASE WHEN octet_length(h.state_json)<=?*octet_length('a') THEN ` + retainedHistoryState + ` END`

func validStoredJobHistory(item historyEntry, projectID, jobID string) bool {
	return len(item.State) <= maxProgressHistory && fitsRetainedHistoryState(len(item.State), len(projectID)) && validStoredJobHistoryContents(item, projectID, jobID)
}

// presentStoredJobHistory shapes the archived response, without rewriting its
// retained source. Legacy entries without any progress keep that shape.
func presentStoredJobHistory(item historyEntry, projectID, jobID string) (historyEntry, bool) {
	if !validStoredJobHistory(item, projectID, jobID) {
		return historyEntry{}, false
	}
	var state map[string]json.RawMessage
	if json.Unmarshal(item.State, &state) != nil {
		return historyEntry{}, false
	}
	raw, ok := state["progress"]
	if !ok {
		return item, true
	}
	var fields map[string]json.RawMessage
	if json.Unmarshal(raw, &fields) != nil {
		return historyEntry{}, false
	}
	if _, ok := fields["blocker"]; ok {
		return item, true
	}
	fields["blocker"] = json.RawMessage(`""`)
	normalized, err := json.Marshal(fields)
	if err != nil {
		return historyEntry{}, false
	}
	state["progress"] = normalized
	item.State, err = json.Marshal(state)
	return item, err == nil
}

func validStoredJobHistoryContents(item historyEntry, projectID, jobID string) bool {
	_, _, valid := decodeStoredJobHistory(item, projectID, jobID)
	return valid
}

func decodeStoredJobHistory(item historyEntry, projectID, jobID string) (job, *progress, bool) {
	var fields map[string]json.RawMessage
	if rejectNullFields(item.State, &fields) != nil {
		return job{}, nil, false
	}
	for _, name := range []string{"id", "project_id", "title", "brief", "worker_id", "status", "revision", "created_at", "updated_at"} {
		if _, ok := fields[name]; !ok {
			return job{}, nil, false
		}
	}
	var retainedProgress *progress
	if raw, ok := fields["progress"]; ok {
		var p progress
		if rejectNullFields(raw, &p) != nil || !validProgress(p) {
			return job{}, nil, false
		}
		var nested map[string]json.RawMessage
		if json.Unmarshal(raw, &nested) != nil {
			return job{}, nil, false
		}
		for _, name := range []string{"summary", "next", "evidence"} {
			value, ok := nested[name]
			if !ok || strings.TrimSpace(string(value)) == "null" {
				return job{}, nil, false
			}
		}
		retainedProgress = &p
		delete(fields, "progress")
	}
	if raw, ok := fields["blockers"]; ok {
		var blockers []jobblocker.Entry
		if json.Unmarshal(raw, &blockers) != nil || len(blockers) > jobblocker.MaxEntries+1 {
			return job{}, nil, false
		}
		seen := map[string]bool{}
		for _, blocker := range blockers {
			if !blocker.Valid() || seen[blocker.ID] {
				return job{}, nil, false
			}
			seen[blocker.ID] = true
		}
		delete(fields, "blockers")
	}
	if raw, ok := fields["quiet_timeout_seconds"]; ok {
		var timeout int
		if json.Unmarshal(raw, &timeout) != nil || timeout < 0 || timeout > jobblocker.MaxQuietSeconds {
			return job{}, nil, false
		}
		delete(fields, "quiet_timeout_seconds")
	}
	if raw, ok := fields["cleared_blocker"]; ok {
		var clear jobblocker.Resolution
		if rejectNullFields(raw, &clear) != nil || !clear.Blocker.Valid() || clear.Outcome == "" {
			return job{}, nil, false
		}
		delete(fields, "cleared_blocker")
	}
	flat, err := json.Marshal(fields)
	var state job
	valid := err == nil && rejectNullFields(flat, &state) == nil && state.ID == jobID && state.ProjectID == projectID && state.Revision == item.Revision && validContextJob(state) && validPrimaryID(item.ActorID) && contextTime(item.CreatedAt)
	return state, retainedProgress, valid
}
