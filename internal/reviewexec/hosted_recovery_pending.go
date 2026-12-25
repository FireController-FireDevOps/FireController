package reviewexec

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"strings"

	"github.com/FireController-FireDevOps/FireController/internal/reviews"
)

const pendingHostedRecoverySQL = `SELECT a.project_id,a.id,c.body_json
FROM review_operations o
JOIN review_execution_attempts a ON a.id=o.attempt_id AND a.operation_id=o.id AND a.project_id=o.project_id AND a.state=o.state
JOIN review_execution_config c ON c.project_id=o.project_id AND c.revision=o.configuration_revision
WHERE o.state IN ('uncertain','active') AND o.channel='hosted'
AND a.provider=? AND a.account=? AND o.capability_fingerprint=?
AND CASE WHEN json_valid(c.body_json) THEN json_extract(c.body_json,'$.capability_id') END=?
AND (a.state='uncertain' OR EXISTS(
 SELECT 1 FROM review_execution_transitions t WHERE t.attempt_id=a.id AND t.revision=a.revision AND t.state='active' AND t.reason IN ('trigger_recovered','supervisor_resumed') AND t.external_id=a.external_id
)) LIMIT 257`

// HostedRecoveryCandidate selects originally admitted work for observation.
// It grants no permission to post, retry a review or claim completed coverage.
type HostedRecoveryCandidate struct {
	OperationID string
	ProjectID   string
	AttemptID   string
	Abandoned   bool
}

const maxHostedRecoveryCandidates = 256

// PendingHostedRecoveries returns the bounded originally bound observation targets.
// Live driver-owned active attempts are excluded. Current project pauses and
// caller grants do not erase the need to observe an already-issued action.
func (e *Engine) PendingHostedRecoveries(ctx context.Context, capabilityID string) ([]HostedRecoveryCandidate, error) {
	if ctx == nil || e == nil || e.store == nil || !identifier.MatchString(capabilityID) {
		return nil, invalid()
	}
	capability, ok := e.capabilities[capabilityID]
	if !ok || capability.ID != capabilityID || !identifier.MatchString(capability.Provider) || !identifier.MatchString(capability.Account) || !hash.MatchString(capability.Fingerprint) || !slices.Contains(capability.Channels, "hosted") {
		return nil, conflict()
	}
	var result []HostedRecoveryCandidate
	err := e.readAdmission(ctx, func(ctx context.Context, tx *sql.Tx) error {
		// Admission bounds all pending work to 256. Read one extra row rather
		// than silently dropping issued targets; two issued attempts on one PR
		// remain a corruption refusal. Several PRs of one repository run side by
		// side once CodeRabbit confirms each (hostedConfirmedRunningSQL).
		rows, err := tx.QueryContext(ctx, pendingHostedRecoverySQL, capability.Provider, capability.Account, capability.Fingerprint, capabilityID)
		if err != nil {
			return err
		}
		type retainedCandidate struct {
			HostedRecoveryCandidate
			configuration string
		}
		var candidates []retainedCandidate
		for rows.Next() {
			var candidate retainedCandidate
			if err = rows.Scan(&candidate.ProjectID, &candidate.AttemptID, &candidate.configuration); err != nil {
				rows.Close()
				return err
			}
			candidates = append(candidates, candidate)
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			return err
		}
		if len(candidates) > maxHostedRecoveryCandidates {
			return hostedRecoveryUnavailable()
		}
		type target struct{ repository, pull int64 }
		targets := map[target]bool{}
		for _, candidate := range candidates {
			// A damaged review is reported and left out; the others are observed.
			a, o, err := checkHostedRecovery(ctx, tx, candidate.HostedRecoveryCandidate, candidate.configuration, capabilityID)
			if damaged, err := damagedRecord(ctx, err); err != nil {
				return err
			} else if damaged {
				var operation string
				if err := tx.QueryRowContext(ctx, `SELECT operation_id FROM review_execution_attempts WHERE id=?`, candidate.AttemptID).Scan(&operation); err != nil {
					return err
				}
				e.skippedRunning(operation, true)
				e.noteUnreadableOperation(ctx, tx, candidate.ProjectID, operation, errHostedRecordUnreadable)
				continue
			}
			if targets[target{a.Anchor.RepositoryID, a.Anchor.PullNumber}] {
				return hostedRecoveryUnavailable()
			}
			e.skippedRunning(o.ID, false)
			targets[target{a.Anchor.RepositoryID, a.Anchor.PullNumber}] = true
			result = append(result, HostedRecoveryCandidate{ProjectID: candidate.ProjectID, OperationID: o.ID, AttemptID: candidate.AttemptID})
		}
		// Abandoned attempts consume only unused observer capacity. They
		// track their original provider check without reacquiring a reservation.
		if len(result) < maxHostedRecoveryCandidates {
			rows, err := tx.QueryContext(ctx, `SELECT o.id,o.project_id,a.id
 FROM review_operations o INDEXED BY review_operations_pending
 JOIN review_execution_attempts a ON a.id=o.attempt_id AND a.operation_id=o.id AND a.project_id=o.project_id
 JOIN review_activity_evidence e ON e.attempt_id=a.id AND e.project_id=o.project_id
 WHERE o.state='cancelled' AND o.reason='operator_abandoned_pending' AND o.channel='hosted' AND a.state=o.state
 AND a.provider=? AND a.account=? AND o.capability_fingerprint=?
 AND coalesce(json_extract(e.body_json,'$.publication_retained'),0)=0
 AND json_extract(e.body_json,'$.check_finished_at') IS NULL
 AND json_extract(e.body_json,'$.ended_without_result_at') IS NULL
 ORDER BY o.created_at,o.id LIMIT ?`, capability.Provider, capability.Account, capability.Fingerprint, maxHostedRecoveryCandidates-len(result))
			if err != nil {
				return err
			}
			defer rows.Close()
			for rows.Next() {
				var candidate HostedRecoveryCandidate
				if err = rows.Scan(&candidate.OperationID, &candidate.ProjectID, &candidate.AttemptID); err != nil {
					return err
				}
				candidate.Abandoned = true
				result = append(result, candidate)
			}
			if err = rows.Err(); err != nil {
				return err
			}
		}
		slices.SortFunc(result, func(a, b HostedRecoveryCandidate) int { return strings.Compare(a.AttemptID, b.AttemptID) })
		return nil
	})
	if err != nil {
		return nil, err
	}
	return result, nil
}

// checkHostedRecovery refuses a candidate whose own records are damaged.
func checkHostedRecovery(ctx context.Context, tx *sql.Tx, candidate HostedRecoveryCandidate, stored, capabilityID string) (Attempt, Operation, error) {
	a, err := readAttempt(ctx, tx, candidate.ProjectID, candidate.AttemptID)
	if err != nil {
		return Attempt{}, Operation{}, err
	}
	o, err := readOperation(ctx, tx, candidate.ProjectID, a.OperationID)
	if err != nil {
		return Attempt{}, Operation{}, err
	}
	resolved, err := reviews.ResolveQueueConfiguration(ctx, tx, candidate.ProjectID, stored)
	if err != nil {
		return Attempt{}, Operation{}, err
	}
	var configuration Configuration
	if !identifier.MatchString(candidate.ProjectID) || !hostedObservationID(candidate.AttemptID, "review_attempt_") || a.Revision < 2 || o.Revision < 1 || o.ConfigurationRevision < 1 || json.Unmarshal([]byte(resolved), &configuration) != nil || validateConfigurationShape(configuration) != nil || encoded(configuration) != resolved || *configuration.ExpectedRevision != o.ConfigurationRevision-1 || configuration.CapabilityID != capabilityID || configuration.Paused || !slices.Contains(configuration.Channels, "hosted") || !slices.Contains(configuration.Queue, o.PullNumber) {
		return Attempt{}, Operation{}, hostedRecoveryUnavailable()
	}
	// Full anchor, intent and final-evidence checks remain owned by the
	// subsequent ReadHostedRecovery call, using this exact target identity.
	if a.Anchor == nil || !validEvidenceAnchor(*a.Anchor) || a.Anchor.PullNumber != o.PullNumber || a.Anchor.CandidateSHA != o.HeadSHA {
		return Attempt{}, Operation{}, hostedRecoveryUnavailable()
	}
	return a, o, nil
}

// AbandonedHostedCheck reads the original check binding after local settlement.
// The previously proved activity provides a lower bound for legacy triggers
// without a retained submission timestamp.
func (e *Engine) AbandonedHostedCheck(ctx context.Context, candidate HostedRecoveryCandidate, capabilityID string) (Attempt, ActivityEvidence, string, error) {
	var attempt Attempt
	var activity ActivityEvidence
	var submitted string
	capability, ok := e.capabilities[capabilityID]
	if !ok || !candidate.Abandoned {
		return attempt, activity, submitted, conflict()
	}
	err := e.readAdmission(ctx, func(ctx context.Context, tx *sql.Tx) error {
		a, err := readAttempt(ctx, tx, candidate.ProjectID, candidate.AttemptID)
		if err != nil {
			return err
		}
		o, err := readOperationBase(ctx, tx, candidate.ProjectID, candidate.OperationID)
		if err != nil {
			return err
		}
		if o.State != "cancelled" || o.Reason != "operator_abandoned_pending" || o.Channel != "hosted" || o.AttemptID != a.ID ||
			a.State != o.State || a.OperationID != o.ID || a.Anchor == nil || a.Anchor.CandidateSHA != o.HeadSHA ||
			o.CapabilityFingerprint != capability.Fingerprint || a.Provider != capability.Provider || a.Account != capability.Account {
			return conflict()
		}
		start, err := readAttemptActivity(ctx, tx, o, a.ExternalID)
		if err != nil || start == nil || start.PublicationRetained || start.CheckFinishedAt != "" || start.EndedWithoutResultAt != "" {
			return err
		}
		attempt, activity = a, *start
		err = tx.QueryRowContext(ctx, `SELECT submitted_at FROM review_hosted_submission_evidence WHERE attempt_id=? AND project_id=? AND head_sha=? AND trigger_id=?`,
			a.ID, a.ProjectID, o.HeadSHA, a.ExternalID).Scan(&submitted)
		if errors.Is(err, sql.ErrNoRows) {
			err = nil
		}
		return err
	})
	return attempt, activity, submitted, err
}
