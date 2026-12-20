package jobs

import (
	"context"
	"database/sql"
	"fmt"

	"github.com/FireController-FireDevOps/FireController/internal/core"
)

// ObservePullBlockers consumes verified source facts inside the observer's
// publication transaction. The repository identity is the stable project binding.
func ObservePullBlockers(projection publicProjectionHook) func(context.Context, *sql.Tx, string, int64, int64, string, string) error {
	return func(ctx context.Context, tx *sql.Tx, project string, repository, pull int64, state, ciProof string) error {
		config, flush := collectPublicProjection(registration{publicProjection: projection})
		scope := core.Scope{ProjectID: project, PrincipalID: "service-job-blockers"}
		predicate := "target_repository=? AND target_pull=? AND kind=?"
		evidence := fmt.Sprintf("repository %d PR #%d", repository, pull)
		if state == "merged" {
			if err := settleJobBlockers(ctx, tx, scope, config, predicate, []any{repository, pull, "pr_merged"}, "pr_merged", evidence); err != nil {
				return err
			}
		}
		outcome := ""
		switch {
		case ciProof != "":
			outcome, evidence = "ci_passed", evidence+" "+ciProof
		case state == "merged":
			outcome = "pr_merged_ci_unproven"
		case state == "closed":
			outcome = "pr_closed"
		default:
			return nil
		}
		if err := settleJobBlockers(ctx, tx, scope, config, predicate, []any{repository, pull, "ci"}, outcome, evidence); err != nil {
			return err
		}
		return flush(ctx, tx, project)
	}
}
