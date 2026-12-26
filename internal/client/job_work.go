package client

// JobWork says whether an unfinished job is being worked on, from what
// FireController recorded.
type JobWork struct {
	State string `json:"state"`
	// Reason says why nobody is working on it: parked, stopped, unassigned,
	// worker_paused, worker_retired, quiet, unreachable or no_answer.
	Reason       string `json:"reason"`
	ApprovedWork string `json:"approved_work"`
	ApprovedBy   string `json:"approved_by"`
	LastMovedAt  string `json:"last_moved_at"`
}

func validApprovedWork(text string) bool { return checkpointText(text, 1000, false) }

// An older service sends no work state, and a finished job has none.
func validJobWork(w *JobWork) bool {
	if w == nil {
		return true
	}
	known := map[string]bool{"working": true, "waiting": true}[w.State] && w.Reason == "" ||
		w.State == "nobody" && map[string]bool{"parked": true, "stopped": true, "unassigned": true, "worker_paused": true, "worker_retired": true, "quiet": true, "unreachable": true, "no_answer": true}[w.Reason]
	return known && validApprovedWork(w.ApprovedWork) && (w.ApprovedBy == "" || validID(w.ApprovedBy)) && validJobProgressTime(w.LastMovedAt)
}
