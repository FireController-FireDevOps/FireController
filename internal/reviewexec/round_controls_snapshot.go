package reviewexec

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/FireController-FireDevOps/FireController/internal/core"
)

// InstalledV7HostedCreditThroughKey fences the legacy Hosted credit proofs at
// cutover. The current writer records provider identities for fresh credits.
const InstalledV7HostedCreditThroughKey = "review_rounds:installed_v7_event_sequence"

func readInstalledV7HostedCreditBoundary(ctx context.Context, q EvidenceQuery) (int64, error) {
	var raw string
	var last int64
	err := q.QueryRowContext(ctx, `SELECT value,COALESCE((SELECT seq FROM sqlite_sequence WHERE name='events'),0)
		FROM metadata WHERE key=?`, InstalledV7HostedCreditThroughKey).Scan(&raw, &last)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	through, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || through < 0 || through > last || strconv.FormatInt(through, 10) != raw {
		return 0, roundUnavailable()
	}
	return through, nil
}

// ValidateRoundSnapshot checks the retained acceptance graph, native completion
// authority and derived progress. It is maintenance validation, not a per-read
// scan or a defense against coherent rewriting of every authoritative row.
func ValidateRoundSnapshot(ctx context.Context, q EvidenceQuery) error {
	var version int
	if err := q.QueryRowContext(ctx, `SELECT value FROM metadata WHERE key='schema:review_rounds'`).Scan(&version); err != nil {
		return err
	}
	if version != roundSchemaVersion {
		return roundUnavailable()
	}
	if err := validateRoundPhysical(ctx, q); err != nil {
		return err
	}
	queries := []string{
		`SELECT EXISTS(SELECT 1 FROM review_round_changes h LEFT JOIN review_round_controls c USING(project_id,pull_number,channel) WHERE c.project_id IS NULL)`,
		`SELECT EXISTS(SELECT 1 FROM review_round_operation_bindings b LEFT JOIN review_operations o ON o.id=b.operation_id LEFT JOIN review_round_controls c ON c.project_id=b.project_id AND c.pull_number=b.pull_number AND c.channel=b.channel LEFT JOIN review_round_changes g ON g.project_id=b.project_id AND g.pull_number=b.pull_number AND g.channel=b.channel AND g.revision=b.grant_revision AND g.epoch=b.epoch WHERE o.id IS NULL OR c.project_id IS NULL OR o.project_id!=b.project_id OR o.pull_number!=b.pull_number OR o.channel!=b.channel OR g.action IS NULL OR g.action!='grant')`,
		`SELECT EXISTS(SELECT 1 FROM review_round_completions c LEFT JOIN review_round_operation_bindings b ON b.operation_id=c.operation_id WHERE b.operation_id IS NULL OR b.project_id!=c.project_id OR b.pull_number!=c.pull_number OR b.channel!=c.channel OR b.epoch!=c.epoch)`,
	}
	legacyThrough, err := readInstalledV7HostedCreditBoundary(ctx, q)
	if err != nil {
		return err
	}
	var invalidIdentity bool
	if err := q.QueryRowContext(ctx, `SELECT EXISTS(
 SELECT 1 FROM review_round_external_members m
 JOIN review_round_external_credits c ON c.batch_id=m.batch_id
 JOIN projects p ON p.id=c.project_id
 LEFT JOIN review_external_hosted_identities x ON x.project_id=m.project_id AND x.run_id=m.run_id
  AND x.repository_id=p.github_repository_id AND x.pull_number=c.pull_number
 WHERE x.run_id IS NULL AND c.batch_id NOT GLOB 'review_operation_*'
 AND NOT EXISTS (
  SELECT 1 FROM events e
  WHERE e.project_id=c.project_id AND e.resource_id=c.batch_id
  AND e.event_type='reviews.external_hosted_settled' AND e.sequence<=?
 )
)`, legacyThrough).Scan(&invalidIdentity); err != nil {
		return err
	}
	if invalidIdentity {
		return roundUnavailable()
	}
	// The settlement-event validator and historical replay still verify the
	// member set and capture for earlier credits without provider identities.
	queries = append(queries, `SELECT EXISTS(
 SELECT 1 FROM review_round_external_members m
 JOIN review_round_external_credits c ON c.batch_id=m.batch_id
 JOIN review_external_hosted_identities x ON x.project_id=m.project_id AND x.run_id=m.run_id
 CROSS JOIN json_each(CASE WHEN typeof(x.review_ids_json)='text' AND octet_length(x.review_ids_json)<=8192
                          AND json_valid(x.review_ids_json) THEN x.review_ids_json ELSE '[null]' END) r
 GROUP BY c.project_id,x.repository_id,c.pull_number,r.value
 HAVING min(r.type='integer')=0 OR count(*)>1)`)

	queries = append(queries,
		`SELECT EXISTS(SELECT 1 FROM review_round_external_credits x LEFT JOIN review_round_controls c USING(project_id,pull_number,channel) LEFT JOIN review_round_changes h ON h.project_id=x.project_id AND h.pull_number=x.pull_number AND h.channel=x.channel AND h.revision=x.revision AND h.epoch=x.epoch WHERE c.project_id IS NULL OR c.epoch<x.epoch OR h.project_id IS NULL OR h.action='close' AND x.batch_id NOT GLOB 'review_operation_*')`,
		`SELECT EXISTS(SELECT 1 FROM review_round_external_members m LEFT JOIN review_round_external_credits x USING(batch_id) WHERE x.batch_id IS NULL OR x.project_id!=m.project_id)`,
		`SELECT EXISTS(SELECT 1 FROM review_round_external_credits x JOIN review_round_completions n USING(project_id,pull_number,channel,epoch,ordinal))`,
	)
	for _, query := range queries {
		var bad bool
		if err := q.QueryRowContext(ctx, query).Scan(&bad); err != nil {
			return err
		}
		if bad {
			return roundUnavailable()
		}
	}
	if err := validateExternalRoundSettlementEvents(ctx, q); err != nil {
		return err
	}
	project, channel := "", ""
	var pull int64
	for {
		rows, err := q.QueryContext(ctx, `SELECT project_id,pull_number,channel FROM review_round_controls WHERE (project_id,pull_number,channel)>(?,?,?) ORDER BY project_id,pull_number,channel LIMIT 64`, project, pull, channel)
		if err != nil {
			return err
		}
		type scope struct {
			project, channel string
			pull             int64
		}
		page := []scope{}
		for rows.Next() {
			var v scope
			if err = rows.Scan(&v.project, &v.pull, &v.channel); err != nil {
				break
			}
			page = append(page, v)
		}
		if err == nil {
			err = rows.Err()
		}
		rows.Close()
		if err != nil {
			return err
		}
		for _, v := range page {
			if err := validateCumulativeRoundHistory(ctx, q, v.project, v.pull, v.channel); err != nil {
				return err
			}
			project, pull, channel = v.project, v.pull, v.channel
		}
		if len(page) < 64 {
			break
		}
	}
	if err := validateRoundBindings(ctx, q, legacyThrough); err != nil {
		return err
	}
	return validateRoundAdoptions(ctx, q)
}

// External credit and its settlement audit event commit together. Validate
// the exact member set from that event, never a reconstruction from today's
// repository. Scan a credited project's event range once, not once per
// credit. The grouped intermediate has at most one row per credited batch.
const externalRoundSettlementEventProofSQL = `WITH matched AS MATERIALIZED (
	SELECT c.batch_id, count(*) AS copies, min(
		CASE WHEN e.revision=1 AND json_type(e.body,'$')='object'
		AND (SELECT count(*) FROM json_each(e.body))=3
		AND json_type(e.body,'$.pull_number')='integer' AND json_extract(e.body,'$.pull_number')=c.pull_number
		AND json_type(e.body,'$.round_counted')='true'
		AND json_type(e.body,'$.run_ids')='array'
		AND json_array_length(e.body,'$.run_ids') BETWEEN 1 AND ?2
		AND json_array_length(e.body,'$.run_ids')=(
			SELECT count(*) FROM review_round_external_members m INDEXED BY review_round_external_members_batch
			WHERE m.batch_id=c.batch_id AND m.project_id=c.project_id)
		AND json_array_length(e.body,'$.run_ids')=(
			SELECT count(DISTINCT j.value) FROM json_each(e.body,'$.run_ids') j
			WHERE j.type='text' AND EXISTS(
				SELECT 1 FROM review_round_external_members m
				WHERE m.project_id=c.project_id AND m.run_id=j.value AND m.batch_id=c.batch_id))
		THEN 1 ELSE 0 END) AS valid
	FROM (
		SELECT project_id,resource_id,revision,
		 CASE WHEN typeof(payload_json)='text' AND octet_length(payload_json)<=?3
		      THEN CASE WHEN json_valid(payload_json) THEN payload_json ELSE '{}' END
		      ELSE '{}' END AS body
		FROM events INDEXED BY events_project_sequence
		WHERE project_id=?1 AND event_type='reviews.external_hosted_settled'
	) e CROSS JOIN review_round_external_credits c ON c.batch_id=e.resource_id AND c.project_id=e.project_id
	GROUP BY c.batch_id
)
SELECT EXISTS(
	SELECT 1 FROM review_round_external_credits c LEFT JOIN matched m ON m.batch_id=c.batch_id
	WHERE c.project_id=?1 AND (
		(c.batch_id GLOB 'review_operation_*' AND m.batch_id IS NOT NULL) OR
		(c.batch_id NOT GLOB 'review_operation_*' AND (m.batch_id IS NULL OR m.copies<>1 OR m.valid<>1))
	)
)`

func validateExternalRoundSettlementEvents(ctx context.Context, q EvidenceQuery) error {
	var after string
	for {
		var project string
		err := q.QueryRowContext(ctx, `SELECT project_id FROM review_round_external_credits
			WHERE project_id>? ORDER BY project_id LIMIT 1`, after).Scan(&project)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		var invalid bool
		// The stored TEXT byte count can double in a UTF-16 image.
		if err := q.QueryRowContext(ctx, externalRoundSettlementEventProofSQL, project, maxExternalRoundMembers, 2*core.MaxEventPayloadBytes).Scan(&invalid); err != nil {
			return err
		}
		if invalid {
			return roundUnavailable()
		}
		after = project
	}
}

// Physical validation precedes keyset traversal: SQLite TEXT affinity alone
// permits BLOB keys that cannot be resumed using a scanned Go string cursor.
func validateRoundPhysical(ctx context.Context, q EvidenceQuery) error {
	expected := map[string]string{}
	definitions := RoundSchemaSQL()
	for _, statement := range definitions {
		fields := strings.Fields(statement)
		if len(fields) < 3 {
			return roundUnavailable()
		}
		name := strings.Split(fields[2], "(")[0]
		expected[name] = strings.TrimSuffix(strings.TrimSpace(statement), ";")
	}
	rows, err := q.QueryContext(ctx, `SELECT CASE WHEN length(name)<=128 THEN name END,CASE WHEN length(CAST(sql AS BLOB))<=16384 THEN sql END FROM sqlite_schema WHERE (tbl_name IN ('review_round_controls','review_round_changes','review_round_operation_bindings','review_round_completions','review_round_external_credits','review_round_external_members') AND (type='table' OR sql IS NOT NULL)) OR name='review_round_operations_scope' LIMIT ?`, len(expected)+1)
	if err != nil {
		return err
	}
	seen := map[string]bool{}
	for rows.Next() {
		var name, definition string
		if err = rows.Scan(&name, &definition); err != nil {
			break
		}
		want, ok := expected[name]
		if !ok || seen[name] || want != strings.TrimSuffix(strings.TrimSpace(definition), ";") {
			err = roundUnavailable()
			break
		}
		seen[name] = true
	}
	if err == nil {
		err = rows.Err()
	}
	rows.Close()
	if err != nil {
		return err
	}
	if len(seen) != len(expected) {
		return roundUnavailable()
	}
	type roundTable struct{ name, integers, text string }
	tables := []roundTable{
		{"review_round_controls", "pull_number revision epoch grant_revision closed minimum maximum taper used dry tapered", "project_id actor_id created_at updated_at channel"},
		{"review_round_changes", "pull_number revision epoch", "project_id channel action body_json worker_id"},
		{"review_round_operation_bindings", "pull_number epoch grant_revision", "operation_id project_id channel"},
		{"review_round_completions", "pull_number epoch ordinal accepted", "operation_id evidence_id project_id channel completed_at"},
	}
	tables = append(tables,
		roundTable{"review_round_external_credits", "pull_number epoch revision ordinal accepted", "batch_id project_id channel completed_at"},
		roundTable{"review_round_external_members", "", "batch_id project_id run_id"},
	)
	for _, table := range tables {
		if table.name == "review_round_controls" {
			table.integers += " initial_dry initially_tapered maximum_unbounded"
			table.text += " origin_source origin_key origin_sha256"
		}
		checks := []string{}
		for _, column := range strings.Fields(table.integers) {
			checks = append(checks, "typeof("+column+")!='integer'")
		}
		for _, column := range strings.Fields(table.text) {
			if column == "operation_id" || column == "evidence_id" || column == "project_id" || column == "batch_id" || column == "run_id" {
				checks = append(checks, column+"=''")
			}
			limit := 128
			if column == "origin_source" || column == "origin_key" {
				limit = 200
			}
			if column == "body_json" {
				limit = 4096
			}
			if column == "created_at" || column == "updated_at" || column == "completed_at" {
				limit = 64
			}
			checks = append(checks, fmt.Sprintf("typeof(%s)!='text' OR length(CAST(%s AS BLOB))>%d", column, column, limit))
		}
		var bad bool
		if err := q.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM "+table.name+" WHERE "+strings.Join(checks, " OR ")+")").Scan(&bad); err != nil {
			return err
		}
		if bad {
			return roundUnavailable()
		}
	}
	return nil
}

type roundProgress struct {
	dry     int64
	tapered bool
	at      string
}

func roundCompletionAuthority(ctx context.Context, q EvidenceQuery, project, operationID string, external bool) (string, int64, error) {
	op, err := readOperation(ctx, q, project, operationID)
	if err != nil {
		return "", 0, err
	}
	partial := usablePartialOperation(op)
	if op.State != "completed" && !partial {
		return "", 0, nil
	}
	proof, err := deriveComparisonProof(ctx, q, project, operationID)
	if err != nil || proof.evidence == "" {
		return "", 0, err
	}
	evidence, state, err := loadReviewAdjudication(ctx, q, project, proof.evidence)
	if err != nil {
		return "", 0, err
	}
	if !state.Finalized {
		return "", 0, nil
	}
	if state.FrozenCounts == nil || evidence.OperationID != operationID || evidence.AttemptID != op.AttemptID || (!evidence.Capture.Review.Complete || evidence.Capture.Review.Outcome != "completed") && !partial {
		return "", 0, roundUnavailable()
	}
	if partial {
		// The installed v7 writer could count usable partial captures.
		// Validate such a retained completion, but never create a new one
		// or infer credit from a failed attempt's adjudication alone.
		through, err := readInstalledV7HostedCreditBoundary(ctx, q)
		if err != nil || through == 0 {
			return "", 0, err
		}
		var installed bool
		err = q.QueryRowContext(ctx, `SELECT EXISTS(
 SELECT 1 FROM review_round_completions c JOIN events f ON f.project_id=c.project_id AND f.resource_id=c.evidence_id
 WHERE c.operation_id=? AND c.project_id=? AND c.evidence_id=? AND c.channel='cli'
 AND f.event_type='review.evidence.finalized' AND f.revision BETWEEN 1 AND ? AND f.sequence<=?)`,
			operationID, project, evidence.ID, state.Revision, through).Scan(&installed)
		if err != nil || !installed {
			return "", 0, err
		}
	}
	if external {
		credited, err := hasCreditedNativeHostedAlias(ctx, q, project, op.PullNumber, evidence.Capture.Hosted)
		if err != nil || credited {
			return "", 0, err
		}
	}
	return evidence.ID, state.FrozenCounts.Accepted, nil
}

// The installed writer could finalize recovered Hosted evidence while its
// round was closed or at capacity. Bind that exception to the original
// finalization and policy, separately from credits for replacement attempts.
func installedV7RecoveryHadNoRound(ctx context.Context, q EvidenceQuery, project string, pull, epoch int64, operation, evidence string, legacyThrough int64) (bool, error) {
	var finalizedSequence int64
	err := q.QueryRowContext(ctx, `SELECT e.sequence FROM events e
	 JOIN review_operations o ON o.project_id=e.project_id AND o.id=?
	 WHERE e.project_id=? AND e.resource_id=? AND e.event_type='review.evidence.finalized'
	 AND e.sequence<=? AND o.reason='hosted_retained_evidence_recovered'
	 ORDER BY e.sequence LIMIT 1`, operation, project, evidence, legacyThrough).Scan(&finalizedSequence)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	// The v7 writer records policy changes and their events atomically. The
	// revision joins immutable scope; only event order establishes when it applied.
	var body string
	err = q.QueryRowContext(ctx, `SELECT h.body_json FROM review_round_changes h
	 JOIN events e ON e.project_id=h.project_id AND e.resource_id=CAST(h.pull_number AS TEXT)||'/hosted'
	  AND e.revision=h.revision AND e.event_type='reviews.rounds_configured'
	  AND json_extract(e.payload_json,'$.pull_number')=h.pull_number
	  AND json_extract(e.payload_json,'$.channel')=h.channel
	  AND json_extract(e.payload_json,'$.revision')=h.revision
	 WHERE h.project_id=? AND h.pull_number=? AND h.channel='hosted' AND h.epoch=? AND e.sequence<?
	 ORDER BY e.sequence DESC LIMIT 1`, project, pull, epoch, finalizedSequence).Scan(&body)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	policy, _, err := decodeRoundHistory(body)
	if err != nil || policy.Closed || policy.MaximumUnbounded {
		return err == nil && policy.Closed, err
	}
	if policy.Used >= policy.Maximum {
		return true, nil
	}
	// Ordinals are contiguous within a validated epoch, so a completion or
	// settlement with a durable event also proves the preceding ordinal prefix.
	// A v7 late-credit row has no dedicated credit event: its archive event
	// proves publication, not necessarily when a later batch counted it.
	var witnessed int64
	err = q.QueryRowContext(ctx, `SELECT MAX(
	 COALESCE((SELECT max(n.ordinal) FROM review_round_completions n
	  WHERE n.project_id=?1 AND n.pull_number=?2 AND n.channel='hosted' AND n.epoch=?3
	  AND EXISTS(SELECT 1 FROM events e WHERE e.project_id=n.project_id AND e.resource_id=n.evidence_id
	   AND e.event_type='review.evidence.finalized' AND e.sequence<?4)),0),
	 COALESCE((SELECT max(c.ordinal) FROM review_round_external_credits c
	  WHERE c.project_id=?1 AND c.pull_number=?2 AND c.channel='hosted' AND c.epoch=?3
	  AND c.batch_id NOT GLOB 'review_operation_*' AND EXISTS(
	   SELECT 1 FROM events e WHERE e.project_id=c.project_id AND e.resource_id=c.batch_id
	   AND e.event_type='reviews.external_hosted_settled' AND e.revision=1 AND e.sequence<?4
	   AND json_extract(e.payload_json,'$.pull_number')=c.pull_number
	   AND json_type(e.payload_json,'$.round_counted')='true')),0))`,
		project, pull, epoch, finalizedSequence).Scan(&witnessed)
	return witnessed >= policy.Maximum, err
}

// A missing native completion is legitimate only with the same retained
// authority at runtime and snapshot validation. Never infer an exemption
// from the current grant or a missing completion alone.
func hostedRoundCompletionExempt(ctx context.Context, q EvidenceQuery, project string, pull, epoch int64, operation, evidence string, legacyThrough int64) (bool, error) {
	return hostedRoundCompletionExemptWithMemo(ctx, q, project, pull, epoch, operation, evidence, legacyThrough, nil)
}

func hostedRoundCompletionExemptWithMemo(ctx context.Context, q EvidenceQuery, project string, pull, epoch int64, operation, evidence string, legacyThrough int64, memo lateHostedReplacementMemo) (bool, error) {
	covered, err := lateHostedCreditCoversReplacement(ctx, q, project, pull, epoch, operation, memo)
	if err != nil || covered {
		return covered, err
	}
	return installedV7RecoveryHadNoRound(ctx, q, project, pull, epoch, operation, evidence, legacyThrough)
}

func validateRoundBindings(ctx context.Context, q EvidenceQuery, legacyThrough int64) error {
	memo := make(lateHostedReplacementMemo)
	last := ""
	for {
		rows, err := q.QueryContext(ctx, `SELECT operation_id,project_id,pull_number,channel,epoch,grant_revision FROM review_round_operation_bindings WHERE operation_id>? ORDER BY operation_id LIMIT 64`, last)
		if err != nil {
			return err
		}
		type binding struct {
			id, project, channel string
			pull, epoch, grant   int64
		}
		page := []binding{}
		for rows.Next() {
			var b binding
			if err = rows.Scan(&b.id, &b.project, &b.pull, &b.channel, &b.epoch, &b.grant); err != nil {
				break
			}
			page = append(page, b)
		}
		if err == nil {
			err = rows.Err()
		}
		rows.Close()
		if err != nil {
			return err
		}
		for _, b := range page {
			if !identifier.MatchString(b.id) || !roundScope(b.project, b.pull, b.channel) {
				return roundUnavailable()
			}
			original, err := readRoundGrant(ctx, q, b.project, b.pull, b.channel, b.grant, b.epoch)
			if err != nil {
				return err
			}
			expected, _, err := roundCompletionAuthority(ctx, q, b.project, b.id, true)
			if err != nil {
				return err
			}
			var actual string
			var ordinal int64
			err = q.QueryRowContext(ctx, `SELECT evidence_id,ordinal FROM review_round_completions WHERE operation_id=?`, b.id).Scan(&actual, &ordinal)
			if expected == "" {
				if !errors.Is(err, sql.ErrNoRows) {
					if err != nil {
						return err
					}
					return roundUnavailable()
				}
			} else if errors.Is(err, sql.ErrNoRows) && b.channel == "hosted" {
				exempt, err := hostedRoundCompletionExemptWithMemo(ctx, q, b.project, b.pull, b.epoch, b.id, expected, legacyThrough, memo)
				if err != nil {
					return err
				}
				if !exempt {
					return roundUnavailable()
				}
			} else if err != nil || actual != expected || ordinal <= original.Used {
				if err != nil {
					return err
				}
				return roundUnavailable()
			}
			last = b.id
		}
		if len(page) < 64 {
			break
		}
	}
	return nil
}
