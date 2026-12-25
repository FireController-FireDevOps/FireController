package reviewexec

import (
	"context"
	"database/sql"
	"fmt"

	"github.com/FireController-FireDevOps/FireController/internal/core"
	"github.com/FireController-FireDevOps/FireController/internal/inbox"
)

func publishNamedCIWatchCompletion(ctx context.Context, tx *sql.Tx, notice core.NamedCIWatchCompletion) error {
	exact := notice.Identity
	body := fmt.Sprintf("PR #%d: CI job %q completed successfully (run %d, attempt %d, job %d).", exact.PullNumber, exact.JobName, exact.RunID, exact.Attempt, exact.JobID)
	id, err := inbox.PublishNewControllerMessageAt(ctx, tx, core.Scope{ProjectID: notice.ProjectID, PrincipalID: "service-named-ci-watch"},
		"named-ci-watch:settled:"+notice.WatchID, notice.WorkerID, body, notice.SettledAt)
	if err == nil && id == "" {
		return core.Fail("conflict", "The named CI watch recipient changed.", 409)
	}
	return err
}
