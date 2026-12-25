package reviewexec

import (
	"context"
	"database/sql"

	"github.com/FireController-FireDevOps/FireController/internal/strictjson"
)

// BuildInstalledV7Policies preserves retained policy revisions and fills the
// receiving and pause defaults used by the installed v7 policy writer.
func BuildInstalledV7Policies(ctx context.Context, tx *sql.Tx) error {
	if _, err := tx.ExecContext(ctx, `UPDATE review_policy_config
 SET body_json=json_insert(body_json,
  '$.paused_channels',json('[]'), '$.block_reviews_on_incoming_findings',json('false'))
 WHERE typeof(body_json)='text' AND json_valid(body_json)
   AND (json_type(body_json,'$.paused_channels') IS NULL
     OR json_type(body_json,'$.block_reviews_on_incoming_findings') IS NULL)`); err != nil {
		return err
	}
	rows, err := tx.QueryContext(ctx, `SELECT CASE WHEN typeof(body_json)='text'
  AND octet_length(body_json)<=1024 THEN body_json END FROM review_policy_config`)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var body sql.NullString
		if err := rows.Scan(&body); err != nil {
			return err
		}
		var policy Policy
		if !body.Valid || strictjson.Decode([]byte(body.String), &policy) != nil ||
			!validPolicy(policy) || policy.BlockReviewsOnIncomingFindings == nil {
			return automaticProjectStateFailure("storage_unavailable", "A retained v7 review policy is invalid.", 500)
		}
	}
	return rows.Err()
}
