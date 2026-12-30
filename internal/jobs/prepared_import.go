package jobs

import (
	"strings"
	"unicode/utf8"

	"github.com/FireController-FireDevOps/FireController/internal/coordimportmodel"
	"github.com/FireController-FireDevOps/FireController/internal/core"
)

// PreparedJob is an explicitly selected historical snapshot. SourceRevision and
// source keys belong in the caller's provenance, not native revision history.
type PreparedJob = coordimportmodel.PreparedJob
type PreparedCheckpoint = coordimportmodel.PreparedCheckpoint

func preparedJobInvalid() error {
	return core.Fail("validation_failed", "Prepared job snapshot is invalid.", 400)
}

func validPreparedSourceKey(value string) bool {
	return len(value) <= 200 && utf8.ValidString(value) && strings.TrimSpace(value) != ""
}

// NormalizePreparedJob validates without rewriting historical text or times.
// Only absent collections become empty collections. It does not allocate IDs.
func NormalizePreparedJob(item PreparedJob) (PreparedJob, error) {
	if !validPreparedSourceKey(item.SourceKey) || item.SourceRevision < 1 ||
		item.Title != strings.TrimSpace(item.Title) || !utf8.ValidString(item.Title) || !utf8.ValidString(item.Brief) ||
		item.WorkerID != "" && !validPrimaryID(item.WorkerID) ||
		!contextTime(item.CreatedAt) || !contextTime(item.UpdatedAt) || len(item.Checkpoints) > 100 {
		return PreparedJob{}, preparedJobInvalid()
	}
	if err := validateContent(item.Title, item.Brief, item.Status); err != nil {
		return PreparedJob{}, err
	}
	checkpoints := make([]PreparedCheckpoint, len(item.Checkpoints))
	seen := make(map[string]bool, len(item.Checkpoints))
	for i, checkpoint := range item.Checkpoints {
		if !validPreparedSourceKey(checkpoint.SourceKey) || seen[checkpoint.SourceKey] || !validPrimaryID(checkpoint.ActorID) ||
			checkpoint.WorkerID != "" && !validPrimaryID(checkpoint.WorkerID) || !contextTime(checkpoint.CreatedAt) {
			return PreparedJob{}, preparedJobInvalid()
		}
		seen[checkpoint.SourceKey] = true
		if err := validateCheckpoint(checkpointRequest{ExpectedJobRevision: 1, Done: checkpoint.Done, Next: checkpoint.Next,
			Blocker: &checkpoint.Blocker, Evidence: checkpoint.Evidence}); err != nil {
			return PreparedJob{}, err
		}
		checkpoint.Evidence = append([]string{}, checkpoint.Evidence...)
		checkpoints[i] = checkpoint
	}
	item.Checkpoints = checkpoints
	return item, nil
}
