package reviews

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"regexp"
	"strconv"

	"github.com/FireController-FireDevOps/FireController/internal/core"
)

const ExternalHostedIdentityDomain = "review_external_hosted_identities"

var externalHostedOriginSnapshot = regexp.MustCompile(`^review_snapshot_[0-9a-f]{32}$`)

type retainedHostedIdentity struct {
	project, run, snapshot, reviewIDs string
	revision, event, repository, pull int64
	tuple                             ExternalHostedIdentityTuple
}

func scanRetainedHostedIdentities(rows *sql.Rows) ([]retainedHostedIdentity, error) {
	defer rows.Close()
	page := make([]retainedHostedIdentity, 0, 64)
	for rows.Next() {
		var r retainedHostedIdentity
		if err := rows.Scan(&r.project, &r.run, &r.snapshot, &r.revision, &r.event, &r.repository, &r.pull,
			&r.tuple.SourceRunID, &r.tuple.HeadSHA, &r.tuple.ProviderAttemptID, &r.reviewIDs); err != nil {
			return nil, err
		}
		if len(r.project) == 0 || len(r.project) > 1024 || !externalHostedOriginSnapshot.MatchString(r.snapshot) ||
			r.revision < 1 || r.event < 1 || r.repository < 1 || r.pull < 1 || r.pull > 2147483647 ||
			len(r.reviewIDs) > ExternalHostedIdentityMaxReviewBytes || json.Unmarshal([]byte(r.reviewIDs), &r.tuple.ReviewIDs) != nil ||
			!r.tuple.Valid() || mustJSON(r.tuple.ReviewIDs) != r.reviewIDs || ExternalHostedRunID(r.project, r.tuple.SourceRunID) != r.run {
			return nil, historyInconsistent()
		}
		page = append(page, r)
	}
	return page, rows.Err()
}

// ValidateExternalHostedIdentitySnapshot reads bounded pages from one stable
// owner transaction. Legacy rows without witnesses are not synthesized. A
// witness whose origin was pruned may survive archivally but does not itself
// make the original run available to settlement.
func ValidateExternalHostedIdentitySnapshot(ctx context.Context, q HistoryQuery) error {
	const rowsSQL = `SELECT
 CASE WHEN typeof(project_id)='text' AND length(CAST(project_id AS BLOB))<=1024 THEN project_id END,
 CASE WHEN typeof(run_id)='text' AND length(CAST(run_id AS BLOB))<=86 THEN run_id END,
 CASE WHEN typeof(origin_snapshot_id)='text' AND length(CAST(origin_snapshot_id AS BLOB))<=96 THEN origin_snapshot_id END,
 CASE WHEN typeof(origin_revision)='integer' THEN origin_revision END,
 CASE WHEN typeof(origin_event_sequence)='integer' THEN origin_event_sequence END,
 CASE WHEN typeof(repository_id)='integer' THEN repository_id END,
 CASE WHEN typeof(pull_number)='integer' THEN pull_number END,
 CASE WHEN typeof(source_run_id)='text' AND length(CAST(source_run_id AS BLOB))<=96 THEN source_run_id END,
 CASE WHEN typeof(head_sha)='text' AND length(CAST(head_sha AS BLOB))<=80 THEN head_sha END,
 CASE WHEN typeof(provider_attempt_id)='text' AND length(CAST(provider_attempt_id AS BLOB))<=72 THEN provider_attempt_id END,
 CASE WHEN typeof(review_ids_json)='text' AND length(CAST(review_ids_json AS BLOB))<=8192 THEN review_ids_json END
 FROM review_external_hosted_identities`
	var project, run string
	for {
		query := rowsSQL
		var args []any
		if project != "" {
			query += " WHERE (project_id,run_id)>(?,?)"
			args = append(args, project, run)
		}
		rows, err := q.QueryContext(ctx, query+" ORDER BY project_id,run_id LIMIT 64", args...)
		if err != nil {
			return err
		}
		page, err := scanRetainedHostedIdentities(rows)
		if err != nil {
			return err
		}
		for _, r := range page {
			if err := validateRetainedHostedIdentityOrigin(ctx, q, r); err != nil {
				return err
			}
			project, run = r.project, r.run
		}
		if len(page) < 64 {
			return ctx.Err()
		}
	}
}

func validateRetainedHostedIdentityOrigin(ctx context.Context, q HistoryQuery, r retainedHostedIdentity) error {
	var eventProof bool
	if err := q.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM events
 WHERE sequence=?1 AND project_id=?2 AND event_type='review.observed' AND actor_id='service-hosted-observer'
 AND resource_id=?3 AND revision=?4 AND json_extract(payload_json,'$.snapshot_id')=?3
 AND json_extract(payload_json,'$.source')='github-hosted-observer'
 AND json_extract(payload_json,'$.pull_number')=?5 AND json_type(payload_json,'$.native_coverage')='false')`,
		r.event, r.project, r.snapshot, r.revision, r.pull).Scan(&eventProof); err != nil {
		return err
	}
	if !eventProof {
		return historyInconsistent()
	}
	var origin bool
	err := q.QueryRowContext(ctx, `SELECT s.snapshot_id=?3 AND s.repository_id=?4 AND s.source='github-hosted-observer'
 AND EXISTS(SELECT 1 FROM review_run_versions v WHERE v.project_id=?1 AND v.id=?5 AND v.version_revision=?2
 AND v.pull_number=?6 AND v.source_run_id=?7 AND v.source='github-hosted-observer' AND v.head_sha=?8 AND v.channel='hosted'
 AND v.complete=1 AND v.attributable=1 AND v.outcome='completed'
 AND NOT EXISTS(SELECT 1 FROM review_run_versions prev WHERE prev.project_id=?1 AND prev.id=?5 AND prev.version_revision<?2))
 FROM review_snapshots s WHERE s.project_id=?1 AND s.revision=?2`, r.project, r.revision, r.snapshot, r.repository,
		r.run, r.pull, r.tuple.SourceRunID, r.tuple.HeadSHA).Scan(&origin)
	if err == nil {
		if !origin {
			return historyInconsistent()
		}
		return nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	// No origin FK: aged backup snapshots may be deleted. Preserve this
	// tuple in an archive only when a surviving floor proves that age.
	var raw string
	if err := q.QueryRowContext(ctx, `SELECT CASE WHEN length(CAST(value AS BLOB))<=38 THEN value END FROM metadata WHERE key=?`,
		core.ReviewHistoryFloorPrefix+r.project).Scan(&raw); err != nil {
		return err
	}
	floor, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || floor <= r.revision || strconv.FormatInt(floor, 10) != raw {
		return historyInconsistent()
	}
	var floorRetained bool
	if err := q.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM review_snapshots WHERE project_id=? AND revision=?)`,
		r.project, floor).Scan(&floorRetained); err != nil {
		return err
	}
	if !floorRetained {
		return historyInconsistent()
	}
	return nil
}
