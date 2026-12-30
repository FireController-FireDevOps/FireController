package inbox

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/FireController-FireDevOps/FireController/internal/core"
	"github.com/FireController-FireDevOps/FireController/internal/opvars"
	"github.com/FireController-FireDevOps/FireController/internal/settingsmodel"
)

const (
	NoticeBranchRed   = "branch_red"
	NoticeQueuedMerge = "queued_merge"
	// NoticeCIUnchanged is a CI notice that waits in the inbox without waking.
	NoticeCIUnchanged = "ci_unchanged"
	// NoticeFrictionReview asks for a mistakes log review. It names no branch.
	NoticeFrictionReview = "friction_review"
	// NoticeProjectReview asks for a look at the Project page. It names no branch.
	NoticeProjectReview = "project_review"
)

// CoordinatorFeedRecipient resolves the current role when a producer has a new fact.
func CoordinatorFeedRecipient(ctx context.Context, tx *sql.Tx, project string) (worker string, quiet bool, err error) {
	mode, err := opvars.ReadSetting(ctx, tx, project, settingsmodel.CoordinatorFeed)
	var failure *core.Error
	if errors.As(err, &failure) && failure.Code == "setting_key_collision" {
		return "", false, nil
	}
	if err != nil || mode.Value == settingsmodel.Off {
		return "", false, err
	}
	worker, err = RoleHolder(ctx, tx, project, RoleCoordinator)
	return worker, mode.Value == settingsmodel.Quiet, err
}

// PublishBranchNotice registers the branch fact in the producer's transaction.
func PublishBranchNotice(ctx context.Context, tx *sql.Tx, scope core.Scope, key, worker, body, kind, branch string, pull int64, checks string, quiet bool) error {
	if (kind == NoticeFrictionReview || kind == NoticeProjectReview) != (branch == "") || branch != "" && !core.ValidBranchName(branch) || !utf8.ValidString(branch) || !utf8.ValidString(checks) {
		return core.Fail("validation_failed", "Branch notice facts are invalid.", 400)
	}
	id, err := PublishControllerMessage(ctx, tx, scope, key, worker, body)
	if err != nil || id == "" {
		return err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO inbox_branch_notices(project_id,message_id,kind,branch,pull_number,checks,quiet)
 VALUES(?,?,?,?,?,?,?) ON CONFLICT(project_id,message_id) DO NOTHING`, scope.ProjectID, id, kind, branch, pull, checks, quiet)
	return err
}

func WithdrawBranchRed(ctx context.Context, tx *sql.Tx, project, branch string) error {
	_, err := tx.ExecContext(ctx, `UPDATE inbox_branch_notices SET inactive=1
 WHERE project_id=? AND kind='branch_red' AND branch=? AND inactive=0`, project, branch)
	return err
}

func WithdrawUnwatchedBranchRed(ctx context.Context, tx *sql.Tx, project string) error {
	_, err := tx.ExecContext(ctx, `UPDATE inbox_branch_notices SET inactive=1
 WHERE project_id=? AND kind='branch_red' AND inactive=0 AND NOT EXISTS (
 SELECT 1 FROM project_watched_branches p,json_each(p.branches_json) w
 WHERE p.project_id=inbox_branch_notices.project_id AND w.value=inbox_branch_notices.branch)`, project)
	return err
}

// PublishBranchRed presents project-local check names in one notice. It
// always wakes: the feed's quiet mode covers merges only.
func PublishBranchRed(ctx context.Context, tx *sql.Tx, scope core.Scope, worker, branch, head, transition string, failed []string) error {
	names := make([]string, 0, 3)
	for _, check := range failed[:min(len(failed), 2)] {
		runes := []rune(strings.Join(strings.Fields(check), " "))
		names = append(names, string(runes[:min(len(runes), 48)]))
	}
	if len(failed) > 2 {
		names = append(names, fmt.Sprintf("%d more", len(failed)-2))
	}
	checks := strings.Join(names, ", ")
	body := fmt.Sprintf("Branch %s is red at %s. Failed checks: %s.", branch, head[:min(len(head), 12)], checks)
	key := fmt.Sprintf("coordinator:branch-red:%x", sha256.Sum256([]byte(branch+"\x00"+transition)))
	return PublishBranchNotice(ctx, tx, scope, key, worker, body, NoticeBranchRed, branch, 0, checks, false)
}

const branchDigestGroups = 3
const branchDigestPulls = 3

type branchMergeGroup struct {
	pulls []int64
	count int
}

type branchDigest struct {
	red    map[string]string
	merges map[string]branchMergeGroup
}

func (d *branchDigest) add(kind, branch, checks string, pull int64) {
	switch kind {
	case NoticeBranchRed:
		if d.red == nil {
			d.red = make(map[string]string)
		}
		d.red[branch] = checks
	case NoticeQueuedMerge:
		if d.merges == nil {
			d.merges = make(map[string]branchMergeGroup)
		}
		group := d.merges[branch]
		if len(group.pulls) < branchDigestPulls {
			group.pulls = append(group.pulls, pull)
		}
		group.count++
		d.merges[branch] = group
	}
}

func (d branchDigest) line() string {
	var groups []string
	overflow := 0
	for _, branch := range slices.Sorted(maps.Keys(d.red)) {
		if len(groups) == branchDigestGroups {
			overflow++
			continue
		}
		group := branch + " red"
		if checks := d.red[branch]; checks != "" {
			group += " (" + checks + ")"
		}
		groups = append(groups, group)
	}
	for _, branch := range slices.Sorted(maps.Keys(d.merges)) {
		group := d.merges[branch]
		if len(groups) == branchDigestGroups {
			overflow += group.count
			continue
		}
		pulls := make([]string, 0, len(group.pulls))
		for _, number := range group.pulls {
			pulls = append(pulls, fmt.Sprintf("#%d", number))
		}
		groups = append(groups, "merged to "+branch+" "+strings.Join(pulls, ", "))
		overflow += group.count - len(group.pulls)
	}
	if overflow > 0 {
		groups = append(groups, fmt.Sprintf("+%d more", overflow))
	}
	return strings.Join(groups, " · ")
}
