// Package workstyle answers "How do you want to work?" for a project: which
// preset its settings are closest to, which one its repository suggests, and
// saving one (docs/work-styles.md). It stores nothing of its own.
package workstyle

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/apiroutes"
	"github.com/FireController-FireDevOps/FireController/internal/core"
	"github.com/FireController-FireDevOps/FireController/internal/gitref"
	"github.com/FireController-FireDevOps/FireController/internal/opvars"
	"github.com/FireController-FireDevOps/FireController/internal/reviewexec"
	"github.com/FireController-FireDevOps/FireController/internal/reviewprovider"
	"github.com/FireController-FireDevOps/FireController/internal/settingsmodel"
	model "github.com/FireController-FireDevOps/FireController/internal/workstylemodel"
)

const (
	// shapeBudget keeps a slow GitHub from holding up the settings page.
	shapeBudget = 4 * time.Second
	shapeAge    = 10 * time.Minute
	shapeRetry  = time.Minute
	shapeLimit  = 512
)

type engine interface {
	ReviewSetup(context.Context, *sql.Tx, string) (reviewexec.ReviewSetup, error)
	SetUpReviews(context.Context, *sql.Tx, core.Scope, reviewexec.ReviewSetup) error
	WorkingShape(context.Context, reviewexec.ReviewSetup) (reviewprovider.WorkingShape, error)
}

type seenShape struct {
	shape   reviewprovider.WorkingShape
	known   bool
	expires time.Time
}

type handler struct {
	store    *core.Store
	engine   engine
	settings opvars.ProjectSettings
	mu       sync.Mutex
	shapes   map[reviewKey]seenShape
}

type reviewKey struct {
	capability string
	repository int64
}

func Register(mux apiroutes.Registrar, store *core.Store, execution engine, settings opvars.ProjectSettings) {
	h := &handler{store: store, engine: execution, settings: settings, shapes: map[reviewKey]seenShape{}}
	apiroutes.Client(mux).HandleFunc("GET /api/v1/projects/{project_id}/work-style", h.read)
	apiroutes.Private(mux).HandleFunc("PUT /api/v1/projects/{project_id}/work-style", h.save)
}

// state is the part of a view that comes from one database snapshot.
type state struct {
	setup  reviewexec.ReviewSetup
	values map[string]string
}

func (h *handler) state(ctx context.Context, tx *sql.Tx, project string) (state, error) {
	setup, err := h.engine.ReviewSetup(ctx, tx, project)
	if err != nil {
		return state{}, err
	}
	out := state{setup: setup, values: map[string]string{}}
	for _, key := range model.Keys() {
		if out.values[key], err = h.settings.Value(ctx, tx, project, key); err != nil {
			return state{}, err
		}
	}
	return out, nil
}

// shape reads the repository, or remembers a recent answer. A failed read only
// means no suggestion.
func (h *handler) shape(ctx context.Context, setup reviewexec.ReviewSetup) (reviewprovider.WorkingShape, bool) {
	if setup.CapabilityID == "" {
		return reviewprovider.WorkingShape{}, false
	}
	key := reviewKey{setup.CapabilityID, setup.RepositoryID}
	h.mu.Lock()
	seen, ok := h.shapes[key]
	h.mu.Unlock()
	if ok && time.Now().Before(seen.expires) {
		return seen.shape, seen.known
	}
	ctx, cancel := context.WithTimeout(ctx, shapeBudget)
	defer cancel()
	shape, err := h.engine.WorkingShape(ctx, setup)
	if err != nil && ok && seen.known {
		// An old answer beats none.
		shape, err = seen.shape, nil
	}
	seen = seenShape{shape: shape, known: err == nil, expires: time.Now().Add(shapeAge)}
	if err != nil {
		seen.expires = time.Now().Add(shapeRetry)
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if len(h.shapes) >= shapeLimit {
		clear(h.shapes)
	}
	h.shapes[key] = seen
	return seen.shape, seen.known
}

// mainBranch is GitHub's answer, or the best guess from the project's settings.
func mainBranch(shape reviewprovider.WorkingShape, values map[string]string) string {
	if shape.MainBranch != "" {
		return shape.MainBranch
	}
	for part := range strings.SplitSeq(values[settingsmodel.WatchedBranches], ",") {
		if part = strings.TrimSpace(part); part != "" && part != values[settingsmodel.IntegrationBranch] {
			return part
		}
	}
	return model.DefaultMain
}

func pushBranch(asked string, shape reviewprovider.WorkingShape, values map[string]string) string {
	for _, branch := range []string{asked, values[settingsmodel.IntegrationBranch], shape.DevelopBranch} {
		if branch != "" {
			return branch
		}
	}
	return model.DefaultBranch
}

func suggest(shape reviewprovider.WorkingShape, known bool) *model.Suggestion {
	switch {
	case !known:
		return nil
	case shape.DevelopBranch != "":
		return &model.Suggestion{Style: model.Develop, Reason: "This repository has a " + shape.DevelopBranch + " branch with work that isn't in " + shape.MainBranch + " yet."}
	case shape.StackedPulls:
		return &model.Suggestion{Style: model.Stacked, Reason: "Some open PRs here build on each other."}
	case shape.AllPulls:
		return &model.Suggestion{Style: model.Simple, Reason: "This repository has no develop branch with unmerged work, and its open PRs don't build on each other."}
	}
	return nil
}

// basis names everything a save depends on, so it does what the preview showed.
func basis(s state, main string) string {
	encoded, _ := json.Marshal([]any{s.values, s.setup, main})
	sum := sha256.Sum256(encoded)
	return hex.EncodeToString(sum[:])
}

func view(s state, shape reviewprovider.WorkingShape, known bool, asked string) model.View {
	main := mainBranch(shape, s.values)
	branch := pushBranch(asked, shape, s.values)
	style, amount := model.Closest(s.values, s.setup.Configured)
	reviews := model.ReviewsUnavailable
	switch {
	case s.setup.Configured:
		reviews = model.ReviewsReady
	case s.setup.CapabilityID != "":
		reviews = model.ReviewsAvailable
	}
	return model.View{
		Styles: model.Styles(main, branch, s.setup.Channels), Amounts: model.Amounts(),
		Current: model.Current{Style: style, Amount: amount, Values: s.values},
		Reviews: reviews, MainBranch: main, Branch: branch, Suggested: suggest(shape, known), DefaultRounds: model.DefaultRounds(), Basis: basis(s, main),
	}
}

func (h *handler) read(w http.ResponseWriter, r *http.Request) {
	scope, err := apiroutes.Authorize(h.store, r)
	if err != nil {
		core.WriteError(w, err)
		return
	}
	query, err := core.QueryKeys(r, "invalid_query", "branch")
	if err == nil && query.Get("branch") != "" && !gitref.ValidBranchName(query.Get("branch")) {
		err = core.Fail("validation_failed", "Use a valid branch name.", 400)
	}
	var current state
	if err == nil {
		err = h.store.Read(r.Context(), scope, func(ctx context.Context, tx *sql.Tx) error {
			current, err = h.state(ctx, tx, scope.ProjectID)
			return err
		})
	}
	if err != nil {
		core.WriteError(w, err)
		return
	}
	shape, known := h.shape(r.Context(), current.setup)
	core.WriteJSON(w, http.StatusOK, view(current, shape, known, query.Get("branch")))
}

func (h *handler) save(w http.ResponseWriter, r *http.Request) {
	scope, err := apiroutes.Authorize(h.store, r)
	if err == nil {
		_, err = core.QueryKeys(r, "invalid_query")
	}
	var input model.SetRequest
	if err == nil {
		err = core.ReadJSONLimit(w, r, &input, 16<<10)
	}
	if err == nil && !input.Valid() {
		err = core.Fail("validation_failed", "Name a way of working, a review amount for the ones with PRs, changes only to the settings it fills in, and the basis from the latest read.", 400)
	}
	var key string
	if err == nil {
		key, err = core.IdempotencyKey(r, "idempotency_key_required")
	}
	var setup reviewexec.ReviewSetup
	if err == nil {
		err = h.store.Read(r.Context(), scope, func(ctx context.Context, tx *sql.Tx) error {
			setup, err = h.engine.ReviewSetup(ctx, tx, scope.ProjectID)
			return err
		})
	}
	if err != nil {
		core.WriteError(w, err)
		return
	}
	shape, known := h.shape(r.Context(), setup)
	saved := []string{}
	result, err := h.store.Mutate(r.Context(), scope, core.Mutation{Operation: "project.work_style.set", Target: scope.ProjectID, Key: key, Request: input}, func(ctx context.Context, tx *sql.Tx) (any, error) {
		current, err := h.state(ctx, tx, scope.ProjectID)
		if err != nil {
			return nil, err
		}
		receipt, err := h.apply(ctx, tx, scope, current, view(current, shape, known, input.Branch), input)
		for _, change := range receipt.Changed {
			saved = append(saved, change.Key)
		}
		return receipt, err
	})
	if err != nil {
		core.WriteError(w, err)
		return
	}
	h.settings.Saved(saved)
	core.WriteJSON(w, http.StatusOK, json.RawMessage(result))
}

// apply writes only the settings that differ, all in the caller's transaction.
func (h *handler) apply(ctx context.Context, tx *sql.Tx, scope core.Scope, current state, shown model.View, input model.SetRequest) (model.Receipt, error) {
	receipt := model.Receipt{Style: input.Style, Changed: []model.Change{}}
	if input.Basis != shown.Basis {
		return receipt, core.Fail(model.CodeChanged, "The project's settings changed since you looked. Check the new preview, then save again.", 409)
	}
	if input.Style == model.Jobs && !current.setup.Configured {
		return receipt, nil
	}
	if input.Style == model.Develop && shown.Branch == shown.MainBranch {
		return receipt, core.Fail("validation_failed", "Agents push to a different branch than "+shown.MainBranch+" in this way of working.", 400)
	}
	if !current.setup.Configured {
		if current.setup.CapabilityID == "" {
			return receipt, core.Fail(model.CodeUnavailable, "PR reviews aren't set up for this project yet. The person who runs this FireController has to connect them first.", 409)
		}
		if err := h.engine.SetUpReviews(ctx, tx, scope, current.setup); err != nil {
			return receipt, err
		}
	}
	wanted := input.Values(shown.Styles)
	if wanted[settingsmodel.RoundDefaults] != "" && wanted[settingsmodel.RoundSizeTiers] != "" {
		return receipt, core.Fail("validation_failed", "Set fixed round limits or round size tiers, not both.", 400)
	}
	for _, key := range model.Keys() {
		value, asked := wanted[key]
		if !asked || model.Same(key, current.values[key], value) {
			continue
		}
		// An earlier write can already have settled this one.
		now, err := h.settings.Value(ctx, tx, scope.ProjectID, key)
		if err == nil && !model.Same(key, now, value) {
			err = h.settings.Set(ctx, tx, scope, key, value)
		}
		if err != nil {
			return receipt, err
		}
		receipt.Changed = append(receipt.Changed, model.Change{Key: key, Before: current.values[key], After: value})
	}
	return receipt, nil
}
