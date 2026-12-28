package reviewexec

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/FireController-FireDevOps/FireController/internal/apiroutes"
	"github.com/FireController-FireDevOps/FireController/internal/core"
	"github.com/FireController-FireDevOps/FireController/internal/inbox"
)

// RecordFixOption is one way out of a hold, in the words that the website and
// the tools both show.
type RecordFixOption struct {
	Action string `json:"action"`
	Label  string `json:"label"`
	Effect string `json:"effect"`
}

var laneNames = map[string]string{"cli": "CLI", "hosted": "Hosted"}

// describe fills in what a hold means and what each action does and may cost.
func (h *RecordHold) describe() {
	lane := laneNames[h.Channel]
	option := func(action, label, effect string) {
		h.Actions = append(h.Actions, RecordFixOption{Action: action, Label: label, Effect: effect})
	}
	h.Actions = nil
	switch h.Record {
	case recordRunning:
		h.Problem = "Can't tell if the last review is still running."
		effect := "Ends this CLI review here, without a result, and lets the PR's reviews go on. It isn't counted as used."
		if h.Channel == "hosted" {
			effect = "Ends this Hosted review here, without a result, and lets the PR's reviews go on. It isn't counted as used. If CodeRabbit is still working on it, the next review may use up one more of its reviews; a result that still comes in is kept as a review from outside FireController."
		}
		option(fixTreatAsEnded, "Treat as ended", effect)
	case recordRounds:
		h.Problem = fmt.Sprintf("Can't tell how many %s reviews are left.", lane)
		option(fixSetRounds, "Set reviews left", fmt.Sprintf("Sets how many more %s reviews this PR gets, on top of the %d already done. 0 means no more. Each one uses CodeRabbit's allowance.", lane, h.Used))
	case recordResult:
		h.Problem = fmt.Sprintf("An earlier %s review can't be read, and no reviews are left to replace it.", lane)
		option(fixSetRounds, "Set reviews left", fmt.Sprintf("The PR can merge after one more full %s review with its findings decided. Sets how many more it gets, at least 1. Each one uses CodeRabbit's allowance.", lane))
	case recordPause:
		h.Problem = "Can't tell if this PR is paused."
		option(fixKeepPaused, "Keep paused", "No automatic reviews of this PR until someone resumes it.")
		option(fixResume, "Resume", "Reviews of this PR go on while it has any left.")
	case recordFindings:
		h.Problem = "Some findings sent to this PR can't be read, so it can't merge."
		option(fixFindingsChecked, "Findings checked", "Lets the PR merge without the findings that can't be read. First look through CodeRabbit's comments on this PR and the PRs next to it. Findings that can be read still count.")
	case recordSettings:
		h.Problem = "Can't read this project's review settings."
		option(fixSaveSettings, "Save settings again", "Goes back to the newest review settings that can be read, and new reviews start again. Running reviews aren't touched. Check the queue and automatic reviews afterwards.")
	}
}

// applies reports whether the hold offers this action.
func (h RecordHold) applies(action string) bool {
	return slices.ContainsFunc(h.Actions, func(o RecordFixOption) bool { return o.Action == action })
}

type recordFixRequest struct {
	PullNumber  int64  `json:"pull_number"`
	Token       string `json:"token"`
	Action      string `json:"action"`
	Reason      string `json:"reason"`
	ReviewsLeft *int64 `json:"reviews_left,omitempty"`
}

type recordFixReceipt struct {
	PullNumber int64    `json:"pull_number"`
	Record     string   `json:"record"`
	Channel    string   `json:"channel,omitempty"`
	Action     string   `json:"action"`
	Reason     string   `json:"reason"`
	WorkerID   string   `json:"worker_id"`
	FixedAt    string   `json:"fixed_at"`
	Check      []string `json:"check,omitempty"`
}

func (e *Engine) readRecordHoldsHTTP(w http.ResponseWriter, r *http.Request) {
	scope, err := apiroutes.Authorize(e.store, r)
	if err != nil {
		core.WriteError(w, err)
		return
	}
	values, err := core.QueryKeys(r, "validation_failed", "pull_number")
	if err != nil {
		core.WriteError(w, err)
		return
	}
	var pull int64
	if raw := values.Get("pull_number"); raw != "" {
		if pull, err = strconv.ParseInt(raw, 10, 32); err != nil || pull < 1 {
			core.WriteError(w, invalid())
			return
		}
	}
	page := struct {
		Items []RecordHold `json:"items"`
		// CoordinatorAsked is false when the project has none; then only
		// operations hears about the holds.
		CoordinatorAsked bool `json:"coordinator_asked"`
		// CanFix says whether the reader may take a choice.
		CanFix bool `json:"can_fix"`
	}{}
	if err = e.store.Read(r.Context(), scope, func(ctx context.Context, tx *sql.Tx) error {
		holds, err := e.collectRecordHolds(ctx, tx, scope.ProjectID, pull, true)
		if page.Items = append([]RecordHold{}, holds...); err != nil || len(holds) == 0 {
			return err
		}
		coordinator, err := inbox.RoleHolder(ctx, tx, scope.ProjectID, inbox.RoleCoordinator)
		if err != nil {
			return err
		}
		page.CoordinatorAsked = coordinator != ""
		var refusal *core.Error
		if err = e.mayFixRecords(ctx, tx, scope); errors.As(err, &refusal) && refusal.Code == "record_fix_forbidden" {
			return nil
		}
		page.CanFix = err == nil
		return err
	}); err != nil {
		core.WriteError(w, err)
		return
	}
	core.WriteJSON(w, http.StatusOK, page)
}

func (e *Engine) fixRecordHTTP(w http.ResponseWriter, r *http.Request) {
	scope, err := apiroutes.Authorize(e.store, r)
	if err != nil {
		core.WriteError(w, err)
		return
	}
	var request recordFixRequest
	if err = core.ReadJSON(w, r, &request); err != nil {
		core.WriteError(w, err)
		return
	}
	left := request.ReviewsLeft
	if request.PullNumber < 0 || request.PullNumber > 2147483647 || !hash.MatchString(request.Token) ||
		strings.TrimSpace(request.Reason) == "" || !safeText(request.Reason, 1024) ||
		(request.Action == fixSetRounds) != (left != nil) || left != nil && (*left < 0 || *left > 1000) {
		core.WriteError(w, invalid())
		return
	}
	key, err := core.IdempotencyKey(r, "idempotency_key_required")
	if err != nil {
		core.WriteError(w, err)
		return
	}
	var operation string
	receipt, err := e.store.Mutate(r.Context(), scope, core.Mutation{Operation: "reviews.record-fix", Target: request.Token, Key: key, Request: request}, func(ctx context.Context, tx *sql.Tx) (any, error) {
		operation = ""
		if err := e.mayFixRecords(ctx, tx, scope); err != nil {
			return nil, err
		}
		receipt, hold, err := e.fixRecordTx(ctx, tx, scope, request)
		operation = hold.OperationID
		return receipt, err
	})
	if err != nil {
		core.WriteError(w, err)
		return
	}
	if operation != "" {
		e.skippedRunning(operation, false)
		e.notifyOperation(operation)
	}
	e.wakeMergeGate()
	e.wakeScheduling()
	core.WriteJSON(w, http.StatusOK, json.RawMessage(receipt))
}

// mayFixRecords lets the project's coordinator and its managers act.
func (e *Engine) mayFixRecords(ctx context.Context, tx *sql.Tx, scope core.Scope) error {
	coordinator, err := inbox.RoleHolder(ctx, tx, scope.ProjectID, inbox.RoleCoordinator)
	if err != nil {
		return err
	}
	if coordinator != "" && scope.WorkerID == coordinator || e.store.AuthorizeProjectManager(ctx, tx, scope) == nil {
		return nil
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	return core.Fail("record_fix_forbidden", "Only this project's coordinator or someone who manages the project can do this.", http.StatusForbidden)
}

func (e *Engine) fixRecordTx(ctx context.Context, tx *sql.Tx, scope core.Scope, request recordFixRequest) (recordFixReceipt, RecordHold, error) {
	none := recordFixReceipt{}
	holds, err := e.recordHolds(ctx, tx, scope.ProjectID, request.PullNumber)
	if err != nil {
		return none, RecordHold{}, err
	}
	at := slices.IndexFunc(holds, func(h RecordHold) bool {
		return h.PullNumber == request.PullNumber && h.Token == request.Token && h.applies(request.Action)
	})
	if at < 0 {
		return none, RecordHold{}, core.Fail("record_hold_changed", "This has changed or was already put right. Nothing was done; look at it again.", http.StatusConflict)
	}
	hold := holds[at]
	receipt := recordFixReceipt{PullNumber: hold.PullNumber, Record: hold.Record, Channel: hold.Channel, Action: request.Action, Reason: strings.TrimSpace(request.Reason), WorkerID: scope.WorkerID, FixedAt: stamp()}
	fix := recordFix{hold: hold, action: request.Action, reason: receipt.Reason, worker: scope.WorkerID, actor: scope.PrincipalID}
	switch request.Action {
	case fixTreatAsEnded:
		if e.reviewDriven(hold.OperationID) {
			return none, hold, core.Fail("review_still_running", "This review is still running here. It ends by itself.", http.StatusConflict)
		}
		err = e.endUnreadableReview(ctx, tx, fix)
	case fixSetRounds:
		more := *request.ReviewsLeft
		if more == 0 && hold.Record == recordResult {
			return none, hold, core.Fail("validation_failed", "The unreadable review needs at least one more to replace it.", http.StatusBadRequest)
		}
		if fix.rounds, err = rebuildRounds(ctx, tx, scope, hold, more, more == 0); err == nil {
			err = insertRecordFix(ctx, tx, fix, receipt.FixedAt)
		}
	case fixKeepPaused, fixResume:
		if err = insertRecordFix(ctx, tx, fix, receipt.FixedAt); err == nil {
			_, err = writePullScheduling(ctx, tx, scope, hold.PullNumber, hold.Revision+1, request.Action == fixKeepPaused, receipt.Reason)
		}
	case fixSaveSettings:
		if receipt.Check, err = e.saveSettingsAgain(ctx, tx, scope, hold); err == nil {
			err = insertRecordFix(ctx, tx, fix, receipt.FixedAt)
		}
	default: // fixFindingsChecked
		err = insertRecordFix(ctx, tx, fix, receipt.FixedAt)
	}
	if err != nil {
		return none, hold, err
	}
	return receipt, hold, core.AppendEvent(ctx, tx, scope, "review.record_fixed", hold.Token, 1, struct {
		PullNumber int64  `json:"pull_number"`
		Record     string `json:"record"`
		Action     string `json:"action"`
		Reason     string `json:"reason"`
	}{hold.PullNumber, hold.Record, request.Action, receipt.Reason})
}
