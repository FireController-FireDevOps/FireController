package reviewexec

import (
	"context"
	"database/sql"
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
			message = "a review result still needs to be recorded"
		case HostedFindingsMissingReason:
			message = "some CodeRabbit findings could not be read"
		case "review_operation_pending":
			message = "a review is running or queued"
		case "routed_findings_pending":
			message, failed = "routed findings are waiting", true
		case "source_obligations_pending":
			message, failed = "review obligations are open", true
		case "review_configuration_changed":
			message, failed = "review configuration or policy changed during proof", true
		case "author_commits_unchecked":
			message = "its commits are being checked to be only from the account that opened it"
		case "review_policy_unconfigured":
			message, failed = "review policy is missing or incomplete", true
		default:
			message = "FireController reported an unrecognized review hold"
		}
		messages = append(messages, message)
	}
	return strings.Join(messages, ", "), failed
}

// Phrases shown when the gate has no review reason to hold the PR.
const (
	mergeGateHoldUnqueued = "not on the review queue, so the merge gate does not assess it"
	mergeGateHoldNextPass = "review work is settled; the merge gate posts on its next pass (every 3 minutes) once the other required checks pass"
)

// mergeGateHold says why the gate has not passed a PR, from the same review
// reasons the gate evaluates. The gate itself posts its hold on GitHub's test
// merge, not the PR head, so a head read alone sees the check as missing.
func (e *Engine) mergeGateHold(ctx context.Context, tx *sql.Tx, project string, number int64, head string) (string, error) {
	current, policy, err := readMergeGateProject(ctx, tx, project)
	if err != nil {
		return "", err
	}
	if !slices.Contains(current.Configuration.Queue, number) {
		return mergeGateHoldUnqueued, nil
	}
	reasons, err := e.mergeGateReasons(ctx, tx, current, policy, number, head)
	if err != nil {
		return "", err
	}
	if len(reasons) == 0 {
		return mergeGateHoldNextPass, nil
	}
	text, _ := MergeGateHoldText(reasons)
	return "held: " + text, nil
}

// gateUnsettled reports a required merge gate check that has not passed.
func gateUnsettled(context, state string) bool {
	return strings.EqualFold(context, reviewprovider.MergeGateContext) && state != "satisfied"
}

// readMergeGateHolds explains the gate for each PR whose gate check has not
// passed; heads maps each PR number to the head that was read. It runs after
// the wait under its own short deadline and is best effort: a failed read
// leaves the PRs out rather than failing the wait.
func (e *Engine) readMergeGateHolds(ctx context.Context, scope core.Scope, heads map[int64]string) map[int64]string {
	if len(heads) == 0 || len(heads) > 100 {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
	defer cancel()
	out := make(map[int64]string, len(heads))
	if err := e.store.Read(ctx, scope, func(ctx context.Context, tx *sql.Tx) error {
		for number, head := range heads {
			hold, err := e.mergeGateHold(ctx, tx, scope.ProjectID, number, head)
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
