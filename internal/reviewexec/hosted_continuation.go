package reviewexec

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/core"
	"github.com/FireController-FireDevOps/FireController/internal/reviews"
)

// Releases before December 2026 could qualify one fresh automatic child.
// No new receipts are minted; retained ones still run, or are invalidated,
// under these rules. Children never mint a new root.
const hostedContinuationDelay = 2 * time.Minute

type hostedContinuation struct {
	Root, Project, Operation, Capture, AnchorJSON, Due, Selection, Child string
	Revision, Scheduling, Configuration, Policy, Event                   int64
	Anchor                                                               Anchor
}

const continuationColumns = `root_attempt,project_id,root_operation,release_revision,capture_sha256,anchor_json,scheduling_revision,configuration_revision,policy_revision,accepted_sequence,not_before,coalesce(child_selection,''),coalesce(child_operation,'')`

func scanContinuation(row interface{ Scan(...any) error }) (*hostedContinuation, error) {
	c := new(hostedContinuation)
	// Distinguish an unreadable retained scalar from a real SQL failure.
	var revision, scheduling, configuration, policy, event any
	err := row.Scan(&c.Root, &c.Project, &c.Operation, &revision, &c.Capture, &c.AnchorJSON, &scheduling, &configuration, &policy, &event, &c.Due, &c.Selection, &c.Child)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var revisionOK, schedulingOK, configurationOK, policyOK, eventOK bool
	c.Revision, revisionOK = revision.(int64)
	c.Scheduling, schedulingOK = scheduling.(int64)
	c.Configuration, configurationOK = configuration.(int64)
	c.Policy, policyOK = policy.(int64)
	c.Event, eventOK = event.(int64)
	if !revisionOK || !schedulingOK || !configurationOK || !policyOK || !eventOK {
		return nil, waitUnavailable()
	}
	if !hash.MatchString(c.Capture) || json.Unmarshal([]byte(c.AnchorJSON), &c.Anchor) != nil || !validEvidenceAnchor(c.Anchor) || encoded(c.Anchor) != c.AnchorJSON {
		return nil, waitUnavailable()
	}
	if _, ok := attemptRecordedTime(c.Due); !ok {
		return nil, waitUnavailable()
	}
	return c, nil
}
func continuationForSelection(ctx context.Context, q EvidenceQuery, project, selection string) (*hostedContinuation, error) {
	return scanContinuation(q.QueryRowContext(ctx, `SELECT `+continuationColumns+` FROM review_hosted_continuations WHERE project_id=? AND child_selection=?`, project, selection))
}

// A later explicit request supersedes even when it has already been cancelled
// or failed. Sequence ordering, not wall time, fences same-timestamp races.
func (e *Engine) validateHostedContinuation(ctx context.Context, tx *sql.Tx, c *hostedContinuation) error {
	if err := validateContinuationAudit(ctx, tx, c); err != nil {
		return err
	}
	a, err := readAttempt(ctx, tx, c.Project, c.Root)
	if err != nil {
		var missing *core.Error
		if errors.As(err, &missing) && missing.Code == "not_found" && missing.Status == 404 {
			// The retained receipt still owns its pull; missing local evidence
			// is not proof that the continuation was superseded.
			return waitUnavailable()
		}
		return err
	}
	o, err := readOperationBase(ctx, tx, c.Project, c.Operation)
	if err != nil {
		return err
	}
	if o.ConfigurationRevision != c.Configuration || o.PolicyRevision != c.Policy {
		return waitUnavailable()
	}
	if a.State != "failed" || a.Revision != c.Revision || a.OperationID != o.ID || o.State != "failed" || o.AttemptID != a.ID || o.Reason != HostedFinishedIncompleteReason || a.Anchor == nil || encoded(*a.Anchor) != c.AnchorJSON {
		return sourceHold("hosted_continuation_changed")
	}
	if err = validateConfirmedHostedSettlement(ctx, tx, a, o); err != nil {
		return err
	}
	if err = validateSettlementObservations(ctx, tx, a, o, false); err != nil {
		return err
	}
	var capture string
	if err = tx.QueryRowContext(ctx, `SELECT capture_sha256 FROM review_hosted_observations WHERE attempt_id=? ORDER BY position DESC LIMIT 1`, a.ID).Scan(&capture); err != nil {
		return err
	}
	if capture != c.Capture {
		return sourceHold("hosted_continuation_changed")
	}
	occupied, err := hostedContinuationSuperseded(ctx, tx, c, a.Anchor.PullNumber)
	if err != nil {
		return err
	}
	if occupied {
		return sourceHold("hosted_continuation_superseded")
	}
	s, err := readScheduling(ctx, tx, c.Project)
	if err != nil {
		return err
	}
	if !s.AutomaticHosted || s.Revision != c.Scheduling {
		return automaticDenied()
	}
	if _, err = e.store.ProjectAutomationScope(ctx, tx, c.Project, s.actor, s.AuthorizingWorkerID, s.credential); err != nil {
		return err
	}
	config, revision, err := readConfiguration(ctx, tx, c.Project)
	if err != nil {
		return err
	}
	if config.Paused || revision != c.Configuration {
		return sourceHold("configuration_changed")
	}
	policy, err := readPolicy(ctx, tx, c.Project)
	if err != nil {
		return err
	}
	if policy.Revision != c.Policy {
		return sourceHold("policy_changed")
	}
	if err = requirePullScheduling(ctx, tx, c.Project, a.Anchor.PullNumber); err != nil {
		return err
	}
	allowed, err := actorAllowed(ctx, tx, c.Project, o.ActorID, o.WorkerID)
	if err != nil {
		return err
	}
	if !allowed {
		return automaticDenied()
	}
	return nil
}
func continuationMatches(c *hostedContinuation, p *SourcePlan) bool {
	a := c.Anchor
	return p.Repository.ID == a.RepositoryID && p.Pull.Number == a.PullNumber && p.Pull.HeadSHA == a.CandidateSHA && p.Pull.BaseSHA == a.BaseSHA && p.Pull.BaseRef == a.BaseRef && p.ParentSHA == a.ParentSHA && p.ParentPullNumber == a.ParentPullNumber
}
func (e *Engine) pendingHostedContinuation(ctx context.Context, tx *sql.Tx, project string, config Configuration) (*hostedContinuation, error) {
	for _, pull := range config.Queue {
		rows, err := tx.QueryContext(ctx, `SELECT `+continuationColumns+` FROM review_hosted_continuations WHERE project_id=? AND child_operation IS NULL AND EXISTS(SELECT 1 FROM review_operations o WHERE o.project_id=review_hosted_continuations.project_id AND o.id=review_hosted_continuations.root_operation AND o.pull_number=?) ORDER BY accepted_sequence DESC LIMIT 2`, project, pull)
		if err != nil {
			return nil, err
		}
		var candidates []*hostedContinuation
		for rows.Next() {
			c, err := scanContinuation(rows)
			if err != nil {
				if isWaitUnavailable(err) {
					continue
				}
				rows.Close()
				return nil, err
			}
			candidates = append(candidates, c)
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			return nil, err
		}
		for _, c := range candidates {
			if e.sampleExecutionTime().Before(mustWaitTime(c.Due)) {
				continue
			}
			if c.Anchor.PullNumber != pull {
				continue
			}
			if c.Selection != "" {
				r, err := readRun(ctx, tx, project, c.Selection)
				if automaticProjectRefused(err) {
					continue // A damaged retained child holds only its own target.
				}
				if err != nil {
					return nil, err
				}
				if !continuationSelectionWait(r) || e.sampleExecutionTime().Before(mustWaitTime(r.UpdatedAt).Add(hostedContinuationDelay)) {
					continue
				}
				if r.Reason == "external_hosted_pending" {
					pending, err := reviews.PendingExternalHosted(ctx, tx, project, c.Anchor.RepositoryID, pull, 1)
					if err != nil {
						return nil, err
					}
					if len(pending) != 0 {
						continue
					}
				}
				if r.Reason == "routed_findings_pending" {
					clear, err := continuationRouteWaitClear(r, func() (int64, error) {
						return readableIncomingRoutes(ctx, tx, project, pull)
					})
					if err != nil {
						return nil, err
					}
					if !clear {
						continue
					}
				}
				if r.Reason == "source_obligations_pending" {
					if err := requireSourceObligationsClear(ctx, tx, project, pull); err != nil {
						if continuationSourceObligationHeld(err) {
							continue
						}
						return nil, err
					}
				}
			}
			if err = e.validateHostedContinuation(ctx, tx, c); err != nil {
				var f *core.Error
				if retainedContinuationUnavailable(err) || errors.As(err, &f) && f.Status < 500 {
					continue
				}
				return nil, err
			}
			return c, nil
		}
	}
	return nil, nil
}
func continuationBasis(c *hostedContinuation) string {
	s := sha256.Sum256([]byte("hosted-continuation-v1:" + c.Root))
	return hex.EncodeToString(s[:])
}

// ValidateHostedContinuationsSnapshot validates provenance and links without
// requiring live authorization (revocation is a legitimate retained state).
func ValidateHostedContinuationsSnapshot(ctx context.Context, tx *sql.Tx) error {
	const pageSize = 64
	query := `SELECT rowid,` + continuationColumns + ` FROM review_hosted_continuations`
	var after int64
	first := true
	for {
		var rows *sql.Rows
		var err error
		if first {
			rows, err = tx.QueryContext(ctx, query+` ORDER BY rowid LIMIT ?`, pageSize)
		} else {
			rows, err = tx.QueryContext(ctx, query+` WHERE rowid > ? ORDER BY rowid LIMIT ?`, after, pageSize)
		}
		if err != nil {
			return err
		}
		var page []*hostedContinuation
		for rows.Next() {
			c, err := scanContinuation(continuationScanFunc(func(args ...any) error {
				return rows.Scan(append([]any{&after}, args...)...)
			}))
			if err != nil {
				rows.Close()
				return err
			}
			page = append(page, c)
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			return err
		}
		if err := validateHostedContinuationSnapshotPage(ctx, tx, page); err != nil {
			return err
		}
		if len(page) < pageSize {
			return nil
		}
		first = false
	}
}

type continuationScanFunc func(...any) error

func (scan continuationScanFunc) Scan(args ...any) error { return scan(args...) }

type continuationAuditKey struct {
	project, root string
	revision      int64
}

type continuationAuditRecord struct {
	count int
	body  string
}

type continuationAuditPair struct {
	qualified, released continuationAuditRecord
}

func (c *hostedContinuation) auditKey() continuationAuditKey {
	return continuationAuditKey{c.Project, c.Root, c.Revision}
}

// Read the two range-based audit facts once per project in this bounded
// snapshot page. Request events still use each receipt's exact sequence.
func readContinuationSnapshotAudits(ctx context.Context, q EvidenceQuery, page []*hostedContinuation) (map[continuationAuditKey]continuationAuditPair, error) {
	byProject := make(map[string][]any)
	for _, c := range page {
		args := byProject[c.Project]
		if len(args) == 0 {
			args = append(args, c.Project)
		}
		byProject[c.Project] = append(args, c.Root, c.Revision)
	}
	out := make(map[continuationAuditKey]continuationAuditPair, len(page))
	for project, args := range byProject {
		if err := readContinuationProjectAudits(ctx, q, project, args, out); err != nil {
			return nil, err
		}
	}
	return out, nil
}

func readContinuationProjectAudits(ctx context.Context, q EvidenceQuery, project string, args []any, out map[continuationAuditKey]continuationAuditPair) error {
	count := (len(args) - 1) / 2
	query := `SELECT resource_id,revision,event_type,count(*),coalesce(max(payload_json),'') FROM events
		WHERE project_id=? AND event_type IN ('review.hosted_continuation_qualified','review.hosted_incomplete_released')
		AND (resource_id,revision) IN (VALUES ` + strings.Repeat("(?,?),", count-1) + `(?,?))
		GROUP BY resource_id,revision,event_type`
	rows, err := q.QueryContext(ctx, query, args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		key := continuationAuditKey{project: project}
		var kind string
		var record continuationAuditRecord
		if err := rows.Scan(&key.root, &key.revision, &kind, &record.count, &record.body); err != nil {
			return err
		}
		pair := out[key]
		switch kind {
		case "review.hosted_continuation_qualified":
			pair.qualified = record
		case "review.hosted_incomplete_released":
			pair.released = record
		}
		out[key] = pair
	}
	return rows.Err()
}

func validateHostedContinuationSnapshotPage(ctx context.Context, tx *sql.Tx, all []*hostedContinuation) error {
	audits, err := readContinuationSnapshotAudits(ctx, tx, all)
	if err != nil {
		return err
	}
	for _, c := range all {
		if err := PassReportedOperation(ctx, tx, validateHostedContinuationRecord(ctx, tx, c, audits), c.Operation); err != nil {
			return err
		}
	}
	return nil
}

func (e *Engine) requireHostedContinuationAnchor(ctx context.Context, tx *sql.Tx, o Operation, anchor Anchor) error {
	c, err := scanContinuation(tx.QueryRowContext(ctx, `SELECT `+continuationColumns+` FROM review_hosted_continuations WHERE project_id=? AND child_operation=?`, o.ProjectID, o.ID))
	if err != nil || c == nil {
		return err
	}
	if !hostedAllowanceSameSource(c.Anchor, anchor) {
		return sourceHold("source_changed")
	}
	return e.validateHostedContinuation(ctx, tx, c)
}

func validateContinuationAudit(ctx context.Context, q EvidenceQuery, c *hostedContinuation) error {
	var record continuationAuditRecord
	if err := q.QueryRowContext(ctx, `SELECT count(*),coalesce(max(payload_json),'') FROM events WHERE project_id=? AND resource_id=? AND revision=? AND event_type='review.hosted_continuation_qualified'`, c.Project, c.Root, c.Revision).Scan(&record.count, &record.body); err != nil {
		return err
	}
	if !continuationQualifiedMatches(c, record) {
		return waitUnavailable()
	}

	if err := q.QueryRowContext(ctx, `SELECT count(*),coalesce(max(payload_json),'') FROM events WHERE project_id=? AND resource_id=? AND revision=? AND event_type='review.hosted_incomplete_released'`, c.Project, c.Root, c.Revision).Scan(&record.count, &record.body); err != nil {
		return err
	}
	if !continuationReleaseMatches(c, record) {
		return waitUnavailable()
	}
	return validateContinuationRequest(ctx, q, c)
}

func continuationQualifiedMatches(c *hostedContinuation, r continuationAuditRecord) bool {
	return r.count == 1 && r.body == encoded(continuationProvenance(c))
}

func continuationReleaseMatches(c *hostedContinuation, r continuationAuditRecord) bool {
	var release struct {
		OperationID string `json:"operation_id"`
		CaptureSHA  string `json:"capture_sha256"`
		ReleasedAt  string `json:"released_at"`
	}
	return r.count == 1 && json.Unmarshal([]byte(r.body), &release) == nil &&
		release.OperationID == c.Operation && release.CaptureSHA == c.Capture &&
		continuationDueMatchesRelease(release.ReleasedAt, c.Due)
}

func validateContinuationRequest(ctx context.Context, q EvidenceQuery, c *hostedContinuation) error {
	var n int
	if err := q.QueryRowContext(ctx, `SELECT count(*) FROM events WHERE project_id=? AND sequence=? AND resource_id=? AND event_type='review.requested'`, c.Project, c.Event, c.Operation).Scan(&n); err != nil {
		return err
	}
	if n != 1 {
		return waitUnavailable()
	}
	return nil
}

// continuationDueMatchesRelease checks the exact delay independently of the
// surrounding retained audit identity checks.
func continuationDueMatchesRelease(releasedAt, due string) bool {
	released, valid := attemptRecordedTime(releasedAt)
	return valid && released.Add(hostedContinuationDelay).Format(time.RFC3339Nano) == due
}

func continuationRefusalReason(err error) string {
	var f *core.Error
	if !errors.As(err, &f) {
		return ""
	}
	if f.Status == 403 {
		return "automation_authorization_changed"
	}
	if f.Code != "review_held" {
		return ""
	}
	d, ok := f.Details.(map[string]string)
	if !ok {
		return ""
	}
	switch d["reason"] {
	case "hosted_continuation_changed", "hosted_continuation_superseded", "configuration_changed", "policy_changed", "source_changed":
		return d["reason"]
	}
	return ""
}

// A read-only selection blocked by another PR ahead in the queue keeps the same receipt
// and selection. This never refunds or replenishes a provider attempt budget.
// Carried-obligation state is local only when its source reader marks it so.
func continuationSourceObligationHeld(err error) bool {
	var failure *core.Error
	return automaticProjectRefused(err) || errors.As(err, &failure) && failure.Code == "review_held"
}

func continuationSelectionWait(r Run) bool {
	if r.State != "held" || r.OperationID != "" {
		return false
	}
	switch r.Reason {
	case "expected_pr_mismatch", "selection_changed", "source_prefix_incomplete", "source_obligations_pending", "routed_findings_pending", "external_hosted_pending", "pull_scheduling_paused":
		return true
	}
	return false
}

// Recheck only the existing route hold. A clear result makes the same
// operation-free selection eligible for normal validation; it does not grant
// an operation, bypass next-review evaluation, or mint a receipt.
func continuationRouteWaitClear(r Run, pending func() (int64, error)) (bool, error) {
	if r.Reason != "routed_findings_pending" || !continuationSelectionWait(r) {
		return false, nil
	}
	n, err := pending()
	var projectFailure *automaticProjectStateError
	var failure *core.Error
	if errors.As(err, &projectFailure) && errors.As(err, &failure) && failure.Code == "storage_unavailable" {
		// An unproven route index holds only its existing receiving pull.
		return false, nil
	}
	return err == nil && n == 0, err
}

// Ordinary automatic selections must not race a retained continuation for its
// own target while serving earlier work. Explicit manual requests remain free
// to supersede it through their existing guarded path.
func (e *Engine) continuationOwnsPull(ctx context.Context, tx *sql.Tx, project string, pull int64) (bool, error) {
	c, err := scanContinuation(tx.QueryRowContext(ctx, `SELECT `+continuationColumns+` FROM review_hosted_continuations WHERE project_id=? AND child_operation IS NULL AND EXISTS(SELECT 1 FROM review_operations o WHERE o.project_id=review_hosted_continuations.project_id AND o.id=review_hosted_continuations.root_operation AND o.pull_number=?) ORDER BY accepted_sequence DESC LIMIT 1`, project, pull))
	if retainedContinuationUnavailable(err) {
		return true, nil // Unknown retained authority holds only its owning pull.
	}
	if err != nil || c == nil {
		return false, err
	}
	if c.Anchor.PullNumber != pull {
		return true, nil
	}
	if c.Selection != "" {
		r, err := readRun(ctx, tx, project, c.Selection)
		if automaticProjectRefused(err) {
			return true, nil
		}
		if err != nil {
			return false, err
		}
		if r.State != "queued" && r.State != "selecting" && !continuationSelectionWait(r) {
			return false, nil
		}
	}
	if err = e.validateHostedContinuation(ctx, tx, c); err != nil {
		if retainedContinuationUnavailable(err) {
			return true, nil
		}
		var f *core.Error
		if errors.As(err, &f) && f.Status < 500 {
			return false, nil
		}
		return false, err
	}
	return true, nil
}
func retainedContinuationUnavailable(err error) bool {
	var failure *core.Error
	return isWaitUnavailable(err) || isStoredUnavailable(err, storedReviewAdmission) ||
		isRetainedOperationDecodeError(err) || IsInvalidHostedPreparationEvidence(err) ||
		errors.As(err, &failure) && failure.Code == "review_settlement_unavailable"
}

func continuationProvenance(c *hostedContinuation) any {
	anchor := sha256.Sum256([]byte(c.AnchorJSON))
	return struct {
		Operation     string `json:"operation_id"`
		Capture       string `json:"capture_sha256"`
		Anchor        string `json:"anchor_sha256"`
		Scheduling    int64  `json:"scheduling_revision"`
		Configuration int64  `json:"configuration_revision"`
		Policy        int64  `json:"policy_revision"`
		Event         int64  `json:"accepted_sequence"`
		Due           string `json:"not_before"`
	}{c.Operation, c.Capture, hex.EncodeToString(anchor[:]), c.Scheduling, c.Configuration, c.Policy, c.Event, c.Due}
}

// An untargeted selection has no pull identity until it creates its ordinary
// review.requested event. Before then, only an explicitly pinned selection
// can supersede a receipt; after then, the operation proves the actual pull.
func hostedContinuationSuperseded(ctx context.Context, tx *sql.Tx, c *hostedContinuation, pull int64) (bool, error) {
	var occupied bool
	err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM review_operations WHERE project_id=? AND channel='hosted' AND pull_number=? AND id<>? AND id<>? AND state IN('queued','preparing','posting','active','uncertain'))
OR EXISTS(SELECT 1 FROM review_execution_evidence WHERE attempt_id=?)
OR EXISTS(SELECT 1 FROM events e JOIN review_operations o ON o.id=e.resource_id AND o.project_id=e.project_id WHERE e.project_id=? AND e.sequence>? AND e.event_type='review.requested' AND o.channel='hosted' AND o.pull_number=? AND o.id<>? AND o.id<>?)
OR EXISTS(SELECT 1 FROM events e JOIN review_selections s ON s.id=e.resource_id AND s.project_id=e.project_id WHERE e.project_id=? AND e.sequence>? AND e.event_type='review.selection_requested' AND s.channel='hosted' AND s.id<>? AND NOT EXISTS(SELECT 1 FROM review_automatic_selections auto WHERE auto.project_id=s.project_id AND auto.selection_id=s.id) AND s.expected_pull_number=?)`, c.Project, pull, c.Operation, c.Child, c.Root, c.Project, c.Event, pull, c.Operation, c.Child, c.Project, c.Event, c.Selection, pull).Scan(&occupied)
	return occupied, err
}

func validateHostedContinuationRecord(ctx context.Context, tx *sql.Tx, c *hostedContinuation, audits map[continuationAuditKey]continuationAuditPair) error {
	a, err := readAttempt(ctx, tx, c.Project, c.Root)
	if err != nil {
		return err
	}
	o, err := readOperationBase(ctx, tx, c.Project, c.Operation)
	if err != nil {
		return err
	}
	if a.OperationID != o.ID || a.Anchor == nil || encoded(*a.Anchor) != c.AnchorJSON || o.Channel != "hosted" || a.Revision < c.Revision || o.ConfigurationRevision != c.Configuration || o.PolicyRevision != c.Policy {
		return waitUnavailable()
	}
	audit := audits[c.auditKey()]
	if !continuationQualifiedMatches(c, audit.qualified) || !continuationReleaseMatches(c, audit.released) {
		return waitUnavailable()
	}
	if err := validateContinuationRequest(ctx, tx, c); err != nil {
		return err
	}
	var state, reason, external string
	var n int
	if err = tx.QueryRowContext(ctx, `SELECT state,reason,external_id FROM review_execution_transitions WHERE attempt_id=? AND revision=?`, c.Root, c.Revision).Scan(&state, &reason, &external); err != nil {
		return err
	}
	if state != "failed" || reason != HostedFinishedIncompleteReason || external != a.ExternalID {
		return waitUnavailable()
	}
	if err = tx.QueryRowContext(ctx, `SELECT count(*) FROM review_hosted_continuations WHERE child_operation=?`, c.Operation).Scan(&n); err != nil {
		return err
	}
	if n != 0 {
		return waitUnavailable()
	}
	if c.Selection != "" {
		r, err := readRun(ctx, tx, c.Project, c.Selection)
		if err != nil {
			return err
		}
		if r.Channel != "hosted" || r.ExpectedPullNumber != c.Anchor.PullNumber || r.ConfigurationRevision != c.Configuration || r.PolicyRevision != c.Policy || r.OperationID != c.Child {
			return waitUnavailable()
		}
		var basis string
		var scheduling int64
		if err = tx.QueryRowContext(ctx, `SELECT basis_sha256,scheduling_revision FROM review_automatic_selections WHERE project_id=? AND selection_id=?`, c.Project, c.Selection).Scan(&basis, &scheduling); err != nil {
			return err
		}
		if basis != continuationBasis(c) || scheduling != c.Scheduling {
			return waitUnavailable()
		}
	} else if c.Child != "" {
		return waitUnavailable()
	}
	if c.Child != "" {
		child, err := readOperationBase(ctx, tx, c.Project, c.Child)
		if err != nil {
			return err
		}
		if child.Channel != "hosted" || child.PullNumber != c.Anchor.PullNumber || child.HeadSHA != c.Anchor.CandidateSHA {
			return waitUnavailable()
		}
	}
	return nil
}
