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
func validStoredJobHistory(item historyEntry, projectID, jobID string) bool {
	var fields map[string]json.RawMessage
	if rejectNullFields(item.State, &fields) != nil {
		return false
	}
	for _, name := range []string{"id", "project_id", "title", "brief", "worker_id", "status", "revision", "created_at", "updated_at"} {
		if _, ok := fields[name]; !ok {
			return false
		}
	}
	if raw, ok := fields["progress"]; ok {
		var p progress
		if rejectNullFields(raw, &p) != nil || !validProgress(p) {
			return false
		}
		var nested map[string]json.RawMessage
		if json.Unmarshal(raw, &nested) != nil {
			return false
		}
		for _, name := range []string{"summary", "next", "evidence"} {
			value, ok := nested[name]
			if !ok || strings.TrimSpace(string(value)) == "null" {
				return false
			}
		}
		delete(fields, "progress")
	}
	if raw, ok := fields["blockers"]; ok {
		var blockers []jobblocker.Entry
		// Recovery edits can retain a bounded compatibility set of typed
		// waits in their snapshots. Keep all other history limits unchanged.
		if json.Unmarshal(raw, &blockers) != nil || len(blockers) > jobblocker.MaxReadableEntries {
			return false
		}
		seen := map[string]bool{}
		for _, blocker := range blockers {
			if !blocker.Valid() || seen[blocker.ID] {
				return false
			}
			seen[blocker.ID] = true
		}
		delete(fields, "blockers")
	}
	if raw, ok := fields["quiet_timeout_seconds"]; ok {
		var timeout int
		if json.Unmarshal(raw, &timeout) != nil || timeout < 0 || timeout > jobblocker.MaxQuietSeconds {
			return false
		}
		delete(fields, "quiet_timeout_seconds")
	}
	if raw, ok := fields["cleared_blocker"]; ok {
		var clear jobblocker.Resolution
		if rejectNullFields(raw, &clear) != nil || !clear.Blocker.Valid() || clear.Outcome == "" {
			return false
		}
		delete(fields, "cleared_blocker")
	}
	flat, err := json.Marshal(fields)
	var state job
	return err == nil && rejectNullFields(flat, &state) == nil && state.ID == jobID && state.ProjectID == projectID && state.Revision == item.Revision && validContextJob(state) && validPrimaryID(item.ActorID) && contextTime(item.CreatedAt)
}
