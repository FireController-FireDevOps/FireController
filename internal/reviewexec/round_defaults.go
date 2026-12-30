package reviewexec

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"github.com/FireController-FireDevOps/FireController/internal/reviewtiers"
	"strconv"

	"github.com/FireController-FireDevOps/FireController/internal/core"
	"github.com/FireController-FireDevOps/FireController/internal/strictjson"
)

type RoundBounds struct {
	Minimum int64 `json:"minimum"`
	Maximum int64 `json:"maximum"`
}

// RoundDefaults affect only the first installation of a PR/channel control.
type RoundDefaults struct {
	Hosted RoundBounds `json:"hosted"`
	CLI    RoundBounds `json:"cli"`
}

func (d *RoundDefaults) UnmarshalJSON(body []byte) error {
	type plain RoundDefaults
	var value plain
	if strictjson.Decode(body, &value) != nil {
		return strictjson.ErrSyntax
	}
	var channels map[string]map[string]json.RawMessage
	if json.Unmarshal(body, &channels) != nil || len(channels) != 2 {
		return strictjson.ErrSyntax
	}
	for _, channel := range []string{"hosted", "cli"} {
		bounds := channels[channel]
		if len(bounds) != 2 || string(bounds["minimum"]) == "null" || len(bounds["minimum"]) == 0 || string(bounds["maximum"]) == "null" || len(bounds["maximum"]) == 0 {
			return strictjson.ErrSyntax
		}
	}
	*d = RoundDefaults(value)
	return nil
}

func validRoundDefaults(value *RoundDefaults) bool {
	if value == nil {
		return true
	}
	for _, bounds := range []RoundBounds{value.Hosted, value.CLI} {
		if bounds.Minimum < 0 || bounds.Maximum < 1 || bounds.Maximum > 1000 || bounds.Minimum > bounds.Maximum {
			return false
		}
	}
	return true
}

func legacyEnrollmentDefaults() RoundDefaults {
	return RoundDefaults{Hosted: RoundBounds{Minimum: 2, Maximum: 3}, CLI: RoundBounds{Minimum: 2, Maximum: 6}}
}

func enrollmentRoundDefaults(ctx context.Context, tx *sql.Tx, project string) (EffectiveRoundDefaults, error) {
	policy, err := readPolicy(ctx, tx, project)
	if err != nil {
		var failure *core.Error
		if errors.As(err, &failure) && failure.Code == "reviews_policy_unconfigured" {
			return effectiveRoundDefaults(nil, nil), nil
		}
		return EffectiveRoundDefaults{}, err
	}
	tiers, err := readRevisionTiers(ctx, tx, policy)
	if err != nil {
		return EffectiveRoundDefaults{}, err
	}
	return effectiveRoundDefaults(policy.Policy.RoundDefaults, tiers), nil
}

func applyEnrollmentTiers(defaults RoundDefaults, table *reviewtiers.Table, files int64) RoundDefaults {
	if table != nil && files > 0 {
		for _, row := range table {
			if files <= row.MaxFiles {
				return RoundDefaults{CLI: RoundBounds{row.CLIMin, row.CLIMax}, Hosted: RoundBounds{row.HostedMin, row.HostedMax}}
			}
		}
	}
	return defaults
}

func sizedEnrollmentDefaults(defaults RoundDefaults, files int64) RoundDefaults {
	table := reviewtiers.BuiltIn()
	return applyEnrollmentTiers(defaults, &table, files)
}

// enrollmentFileCount takes no provider action. Existing unbound display
// counts, inherited counts for a different comparison, and unobserved PRs
// cannot select a tier.
func enrollmentFileCount(ctx context.Context, q enrollmentQuery, project string, pull int64) int64 {
	var installed bool
	if err := q.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM sqlite_schema WHERE name='review_current_pulls' AND type='table')`).Scan(&installed); err != nil || !installed {
		return 0
	}
	path := `$.enrollment_files."` + strconv.FormatInt(pull, 10) + `"`
	var files int64
	if err := q.QueryRowContext(ctx, `SELECT json_extract(e.payload_json, ?3) FROM review_current_pulls c
 JOIN review_pull_memberships m ON m.project_id=c.project_id AND m.number=c.number AND m.start_revision=c.start_revision
 JOIN review_pull_versions v ON v.project_id=m.project_id AND v.number=m.number AND v.version_revision=m.version_revision
 JOIN review_snapshots s ON s.project_id=v.project_id AND s.revision=v.version_revision
 JOIN events e ON e.project_id=s.project_id AND e.resource_id=s.snapshot_id AND e.revision=s.revision AND e.event_type='review.observed'
 WHERE c.project_id=?1 AND c.number=?2 AND v.state='open' AND v.head_sha<>'' AND v.base_sha<>'' AND v.base_ref<>''
 AND json_type(e.payload_json, ?3)='integer'
 AND json_type(v.metadata_json, '$.diff.files')='integer'
 AND json_extract(v.metadata_json, '$.diff.files')=json_extract(e.payload_json, ?3)`, project, pull, path).Scan(&files); err != nil {
		return 0
	}
	return files
}
