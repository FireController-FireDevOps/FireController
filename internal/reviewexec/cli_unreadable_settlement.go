package reviewexec

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"math"
	"slices"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/core"
	"github.com/FireController-FireDevOps/FireController/internal/reviews"
)

const cliUnreadableSettlementReason = "cli_capture_unreadable"

// CLICaptureRefusal describes a decoder refusal after a complete private read.
type CLICaptureRefusal string

const (
	CLICaptureInvalidJSON     CLICaptureRefusal = "invalid_json"
	CLICaptureLegacyVersion   CLICaptureRefusal = "legacy_without_timing"
	CLICaptureInvalidEnvelope CLICaptureRefusal = "invalid_envelope"
)

// SettleUnreadableCLI records a trusted local capture inspection. A digest is
// custody metadata. It cannot substitute for the original process exit proof.
func (e *Engine) SettleUnreadableCLI(ctx context.Context, capabilityID string, expected Attempt, digest string, bytes int64, refusal CLICaptureRefusal) (Attempt, error) {
	if ctx == nil || e == nil || e.store == nil || expected.Anchor == nil || !hash.MatchString(digest) || bytes < 1 || bytes > MaxCLICaptureBytes {
		return Attempt{}, invalid()
	}
	switch refusal {
	case CLICaptureInvalidJSON, CLICaptureLegacyVersion, CLICaptureInvalidEnvelope:
	default:
		return Attempt{}, invalid()
	}
	capability, ok := e.capabilities[capabilityID]
	if !ok || !slices.Contains(capability.Channels, "cli") {
		return Attempt{}, conflict()
	}
	return e.advanceGuarded(ctx, expected.ProjectID, expected.ID, expected.Revision, "failed", cliUnreadableSettlementReason, "", nil, func(ctx context.Context, tx *sql.Tx, a Attempt, o Operation) error {
		if a.State != "uncertain" || a.Revision < 3 || a.Revision == math.MaxInt64 || o.Revision == math.MaxInt64 ||
			o.State != a.State || o.AttemptID != a.ID || o.ID != expected.OperationID ||
			a.Anchor == nil || *a.Anchor != *expected.Anchor || !validEvidenceAnchor(*a.Anchor) ||
			a.Anchor.PullNumber != o.PullNumber || a.Anchor.CandidateSHA != o.HeadSHA || a.ExternalID != "" || a.Intent != "" ||
			!capability.matchesCLIRecovery(o, a) {
			return conflict()
		}
		switch o.Reason {
		case "supervisor_interrupted", "capture_retention_failed", "capture_disk_full", "capture_disk_quota":
		default:
			return conflict()
		}
		var ended, admitted, currentAt, configuration string
		err := tx.QueryRowContext(ctx, `SELECT r.execution_ended_at,initial.created_at,current.created_at,c.body_json
FROM review_execution_reservations r
JOIN review_execution_transitions initial ON initial.attempt_id=r.attempt_id AND initial.revision=2 AND initial.state='active' AND initial.reason='admitted'
JOIN review_execution_transitions current ON current.attempt_id=r.attempt_id AND current.revision=? AND current.state='uncertain' AND current.reason=? AND current.external_id=''
JOIN review_execution_config c ON c.project_id=? AND c.revision=?
JOIN projects p ON p.id=c.project_id AND p.github_repository_id=r.repository_id
WHERE r.attempt_id=? AND r.provider=? AND r.account=? AND r.action_class='cli' AND r.repository_id=? AND r.pull_number=?
AND NOT EXISTS (SELECT 1 FROM review_execution_evidence v WHERE v.attempt_id=r.attempt_id)`,
			a.Revision, o.Reason, a.ProjectID, o.ConfigurationRevision, a.ID, a.Provider, a.Account, a.Anchor.RepositoryID, a.Anchor.PullNumber).Scan(&ended, &admitted, &currentAt, &configuration)
		if errors.Is(err, sql.ErrNoRows) {
			return conflict()
		}
		if err != nil {
			return err
		}
		exit, exitOK := attemptRecordedTime(ended)
		admission, admissionOK := attemptRecordedTime(admitted)
		current, currentOK := attemptRecordedTime(currentAt)
		now := e.sampleAttemptTime()
		if now.Before(current) {
			now = current
		}
		if !exitOK || !admissionOK || !currentOK || exit.Before(admission) || exit.After(now.Add(5*time.Second)) {
			return conflict()
		}
		if err := validateSettlementAdmission(ctx, tx, a, o, currentAt); err != nil {
			return err
		}
		configuration, err = reviews.ResolveQueueConfiguration(ctx, tx, a.ProjectID, configuration)
		if err != nil {
			return err
		}
		var original Configuration
		if json.Unmarshal([]byte(configuration), &original) != nil || validateConfigurationShape(original) != nil ||
			encoded(original) != configuration || *original.ExpectedRevision != o.ConfigurationRevision-1 ||
			original.CapabilityID != capabilityID || original.Paused || !slices.Contains(original.Channels, "cli") || !slices.Contains(original.Queue, o.PullNumber) {
			return conflict()
		}
		audit := struct {
			OperationID string            `json:"operation_id"`
			Provider    string            `json:"provider"`
			Account     string            `json:"account"`
			Anchor      Anchor            `json:"anchor"`
			EndedAt     string            `json:"execution_ended_at"`
			SHA256      string            `json:"capture_sha256"`
			Bytes       int64             `json:"capture_bytes"`
			Refusal     CLICaptureRefusal `json:"refusal"`
		}{o.ID, a.Provider, a.Account, *a.Anchor, ended, digest, bytes, refusal}
		return core.AppendEvent(ctx, tx, core.Scope{ProjectID: a.ProjectID, PrincipalID: o.ActorID, WorkerID: o.WorkerID}, "review.cli_capture_unreadable", a.ID, a.Revision+1, audit)
	})
}
