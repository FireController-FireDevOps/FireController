package reviewexec

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/core"
	"github.com/FireController-FireDevOps/FireController/internal/reviewprovider"
)

// mergeGateHoldHeader opts a CI wait or readiness read into merge_gate_hold.
// Clients that decode strictly never receive the field unasked.
const mergeGateHoldHeader = "X-FC-Merge-Gate-Hold"

func mergeGateHoldRequested(r *http.Request) bool {
	return len(r.Header.Values(mergeGateHoldHeader)) == 1 && r.Header.Get(mergeGateHoldHeader) == "1"
}

// MergeGateHoldText words the merge gate's review reasons, as posted on the
// test merge's status and shown beside a missing gate check. failed marks
// reasons the gate reports as failure rather than pending.
func MergeGateHoldText(reasons []string) (text string, failed bool) {
	messages := make([]string, 0, len(reasons))
	for _, reason := range reasons {
		var message string
		switch reason {
		case "review_rounds_pending":
			message = "required reviews are still due"
		case "review_evidence_pending":
			message = "a finished review still needs its result or findings dealt with"
		case HostedFindingsMissingReason:
			message = "some CodeRabbit findings could not be read, so an agent must check that review"
		case "review_operation_pending":
			message = "a review is running or queued"
		case "routed_findings_pending":
			message, failed = "findings sent here from other PRs still need dealing with", true
		case "source_obligations_pending":
			message, failed = "review work carried over to this PR is unfinished", true
		case "review_configuration_changed":
			message, failed = "review settings changed during the check; it will check again", true
		case "review_policy_unconfigured":
			message, failed = "this project's review settings are missing or incomplete", true
		default:
			message = "a review hold this version of FireController cannot name"
		}
		messages = append(messages, message)
	}
	return strings.Join(messages, ", "), failed
}

// Phrases shown when the gate has no review reason to hold the PR.
const (
	mergeGateHoldUnqueued = "not on the review queue, so the merge gate does not assess it"
	mergeGateHoldNextPass = "review work is settled. Check the gate status on GitHub's test merge. The gate normally rechecks every 3 minutes."
)

// gateHoldPull is the comparison a gate hold explains.
type gateHoldPull struct {
	head string
	base string
	// delivery is the repository's default branch, the only one the gate
	// covers. Empty means the reader does not know it.
	delivery string
}

// mergeGateHoldStacked tells a stacked PR that waiting will not bring the gate:
// it covers only PRs based on the default branch.
func mergeGateHoldStacked(base, delivery string) string {
	return fmt.Sprintf("the merge gate only assesses PRs based on %s, and this one is based on %s: once the PRs below it have merged, change its base to %s", delivery, base, delivery)
}

// lastGateHold describes a previous decision, never a fresh CI verdict.
// A push or retarget makes that explanation irrelevant.
func (e *Engine) lastGateHold(project string, number int64, pull gateHoldPull) string {
	e.mergeGates.mu.Lock()
	defer e.mergeGates.mu.Unlock()
	watch := e.mergeGates.projects[project]
	if watch == nil || pull.head == "" || pull.base == "" {
		return ""
	}
	state := watch.states[number]
	if state.Approved || state.Head != pull.head || state.Base != pull.base {
		return ""
	}
	return cmp.Or(state.Refused, state.Holding)
}

// mergeGateHold says why the gate has not passed a PR, from the same base and
// review reasons the gate evaluates. The gate itself posts its hold on GitHub's
// test merge, not the PR head, so a head read alone sees the check as missing.
func (e *Engine) mergeGateHold(ctx context.Context, tx *sql.Tx, project string, number int64, pull gateHoldPull) (string, error) {
	current, policy, err := readMergeGateProject(ctx, tx, project)
	if err != nil {
		return "", err
	}
	if !slices.Contains(current.Configuration.Queue, number) {
		return mergeGateHoldUnqueued, nil
	}
	reasons, err := e.mergeGateReasons(ctx, tx, current, policy, number)
	if err != nil {
		return "", err
	}
	text, _ := MergeGateHoldText(reasons)
	if pull.delivery == "" {
		if pull.delivery, err = storedDeliveryBranch(ctx, tx, project, number); err != nil {
			return "", err
		}
	}
	if pull.base != "" && pull.delivery != "" && pull.base != pull.delivery {
		stacked := mergeGateHoldStacked(pull.base, pull.delivery)
		if text != "" {
			stacked += "; also held: " + text
		}
		return stacked, nil
	}
	if text != "" {
		return "held: " + text, nil
	}
	if reason := e.lastGateHold(project, number, pull); reason != "" {
		return "last merge gate check: " + reason, nil
	}
	return mergeGateHoldNextPass, nil
}

// storedDeliveryBranch reads the default branch kept with the PR's last source
// read; empty when none was kept.
func storedDeliveryBranch(ctx context.Context, tx *sql.Tx, project string, number int64) (string, error) {
	var branch string
	err := tx.QueryRowContext(ctx, `SELECT coalesce(json_extract(v.metadata_json,'$.branches.delivery_ref'),'')
FROM review_current_pulls p
JOIN review_pull_memberships m ON m.project_id=p.project_id AND m.number=p.number AND m.start_revision=p.start_revision
JOIN review_pull_versions v ON v.project_id=m.project_id AND v.number=m.number AND v.version_revision=m.version_revision
WHERE p.project_id=? AND p.number=? AND json_valid(v.metadata_json)`, project, number).Scan(&branch)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return branch, err
}

// gateUnsettled reports a required merge gate check that has not passed.
func gateUnsettled(context, state string) bool {
	return strings.EqualFold(context, reviewprovider.MergeGateContext) && state != "satisfied"
}

// readMergeGateHolds explains the gate for each PR whose gate check has not
// passed; pulls maps each PR number to the comparison that was read. It runs after
// the wait under its own short deadline and is best effort: a failed read
// leaves the PRs out rather than failing the wait.
func (e *Engine) readMergeGateHolds(ctx context.Context, scope core.Scope, pulls map[int64]gateHoldPull) map[int64]string {
	if len(pulls) == 0 || len(pulls) > 100 {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
	defer cancel()
	out := make(map[int64]string, len(pulls))
	if err := e.store.Read(ctx, scope, func(ctx context.Context, tx *sql.Tx) error {
		for number, pull := range pulls {
			hold, err := e.mergeGateHold(ctx, tx, scope.ProjectID, number, pull)
			if err != nil {
				return err
			}
			out[number] = hold
		}
		return nil
	}); err != nil {
		return nil
	}
	return out
}
