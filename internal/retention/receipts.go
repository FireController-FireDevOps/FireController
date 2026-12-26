package retention

import (
	"context"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/core"
)

func pruneReceipts(ctx context.Context, p *pass, cutoff time.Time) error {
	// The queue-add key identifies author-enrolled PRs for work waits and retirement.
	// A restored PR can reuse closed round controls even after a full
	// observation has dropped its row from review_current_pulls.
	return p.delete(ctx, "receipts", `created_at < ? AND NOT (
 operation='reviews.queue.add' AND key GLOB 'auto-enroll:[0-9]*:[0-9]*'
 AND (EXISTS (SELECT 1 FROM review_current_pulls p WHERE p.project_id=receipts.project_id
 AND p.number=CAST(substr(receipts.key,length('auto-enroll:')+1) AS INTEGER))
 OR EXISTS (SELECT 1 FROM review_retired_versions r WHERE r.project_id=receipts.project_id
 AND r.number=CAST(substr(receipts.key,length('auto-enroll:')+1) AS INTEGER))))`, core.ReceiptTimestamp(cutoff))
}
