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
	ContactRed   = "branch_red"
	ContactMerge = "queued_merge"
	// ContactCIUnchanged is a CI notice that waits in the inbox without waking.
	ContactCIUnchanged = "ci_unchanged"
)

// ContactFeedRecipient resolves the current role when a producer has a new fact.
func ContactFeedRecipient(ctx context.Context, tx *sql.Tx, project string) (worker string, quiet bool, err error) {
	mode, err := opvars.ReadSetting(ctx, tx, project, settingsmodel.ContactFeed)
	var failure *core.Error
	if errors.As(err, &failure) && failure.Code == "setting_key_collision" {
		return "", false, nil
	}
	if err != nil || mode.Value == settingsmodel.Off {
		return "", false, err
	}
	worker, err = RoleHolder(ctx, tx, project, RoleContact)
	return worker, mode.Value == settingsmodel.Quiet, err
}

// PublishContactNotice registers the branch fact in the producer's transaction.
func PublishContactNotice(ctx context.Context, tx *sql.Tx, scope core.Scope, key, worker, body, kind, branch string, pull int64, checks string, quiet bool) error {
	if !core.ValidBranchName(branch) || !utf8.ValidString(branch) || !utf8.ValidString(checks) {
		return core.Fail("validation_failed", "Contact feed branch facts are invalid.", 400)
	}
	id, err := PublishControllerMessage(ctx, tx, scope, key, worker, body)
	if err != nil || id == "" {
		return err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO inbox_contact_notices(project_id,message_id,kind,branch,pull_number,checks,quiet)
 VALUES(?,?,?,?,?,?,?) ON CONFLICT(project_id,message_id) DO NOTHING`, scope.ProjectID, id, kind, branch, pull, checks, quiet)
	return err
}

func WithdrawContactRed(ctx context.Context, tx *sql.Tx, project, branch string) error {
	_, err := tx.ExecContext(ctx, `UPDATE inbox_contact_notices SET inactive=1
 WHERE project_id=? AND kind='branch_red' AND branch=? AND inactive=0`, project, branch)
	return err
}

func WithdrawUnwatchedContactRed(ctx context.Context, tx *sql.Tx, project string) error {
	_, err := tx.ExecContext(ctx, `UPDATE inbox_contact_notices SET inactive=1
 WHERE project_id=? AND kind='branch_red' AND inactive=0 AND NOT EXISTS (
 SELECT 1 FROM project_watched_branches p,json_each(p.branches_json) w
 WHERE p.project_id=inbox_contact_notices.project_id AND w.value=inbox_contact_notices.branch)`, project)
	return err
}

// PublishContactRed presents project-local check names in one notice. It
// always wakes: the feed's quiet mode covers merges only.
func PublishContactRed(ctx context.Context, tx *sql.Tx, scope core.Scope, worker, branch, head, transition string, failed []string) error {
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
	key := fmt.Sprintf("contact:branch-red:%x", sha256.Sum256([]byte(branch+"\x00"+transition)))
	return PublishContactNotice(ctx, tx, scope, key, worker, body, ContactRed, branch, 0, checks, false)
}

const contactDigestGroups = 3
const contactDigestPulls = 3

type contactMergeGroup struct {
	pulls []int64
	count int
}

type contactDigest struct {
	red    map[string]string
	merges map[string]contactMergeGroup
}

func (d *contactDigest) add(kind, branch, checks string, pull int64) {
	switch kind {
	case ContactRed:
		if d.red == nil {
			d.red = make(map[string]string)
		}
		d.red[branch] = checks
	case ContactMerge:
		if d.merges == nil {
			d.merges = make(map[string]contactMergeGroup)
		}
		group := d.merges[branch]
		if len(group.pulls) < contactDigestPulls {
			group.pulls = append(group.pulls, pull)
		}
		group.count++
		d.merges[branch] = group
	}
}

func (d contactDigest) line() string {
	var groups []string
	overflow := 0
	for _, branch := range slices.Sorted(maps.Keys(d.red)) {
		if len(groups) == contactDigestGroups {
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
		if len(groups) == contactDigestGroups {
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
