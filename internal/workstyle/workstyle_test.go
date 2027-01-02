package workstyle_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/FireController-FireDevOps/FireController/internal/core"
	"github.com/FireController-FireDevOps/FireController/internal/instancehealth"
	"github.com/FireController-FireDevOps/FireController/internal/jobs"
	"github.com/FireController-FireDevOps/FireController/internal/opvars"
	"github.com/FireController-FireDevOps/FireController/internal/reviewexec"
	"github.com/FireController-FireDevOps/FireController/internal/reviewprovider"
	"github.com/FireController-FireDevOps/FireController/internal/server"
	"github.com/FireController-FireDevOps/FireController/internal/settingsmodel"
	"github.com/FireController-FireDevOps/FireController/internal/workstyle"
	model "github.com/FireController-FireDevOps/FireController/internal/workstylemodel"
)

type shapes struct {
	shape reviewprovider.WorkingShape
	err   error
}

func (s *shapes) ReadWorkingShape(context.Context, int64) (reviewprovider.WorkingShape, error) {
	return s.shape, s.err
}

type fixture struct {
	t                      *testing.T
	store                  *core.Store
	mux                    *http.ServeMux
	shapes                 *shapes
	admin, manager, writer string
	project, worker        string
	keys                   int
}

func setup(t *testing.T, selectable ...string) *fixture {
	t.Helper()
	dir := t.TempDir()
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	store, err := core.Open(t.Context(), dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	for _, ensure := range []func(context.Context, *core.Store) error{jobs.EnsureSchema, opvars.EnsureSchema, reviewexec.EnsureSchema} {
		if err := ensure(t.Context(), store); err != nil {
			t.Fatal(err)
		}
	}
	engine, err := reviewexec.New(store, []reviewexec.Capability{{ID: "rabbit", Provider: "coderabbit", Account: "account", Channels: []string{"cli", "hosted"}}},
		reviewexec.WithManagerSelectableCapabilities(selectable), reviewexec.WithQueueSortingWrites(true))
	if err != nil {
		t.Fatal(err)
	}
	f := &fixture{t: t, store: store, mux: http.NewServeMux(), shapes: &shapes{err: errors.New("offline")}}
	engine.SetWorkingShapeReader("rabbit", f.shapes)
	token, err := os.ReadFile(filepath.Join(dir, "bootstrap-admin.token"))
	if err != nil {
		t.Fatal(err)
	}
	f.admin = strings.TrimSpace(string(token))
	f.mux.Handle("/", server.New(store, server.WithRepositoryResolver(func(_ context.Context, name string) (server.RepositoryIdentity, error) {
		return server.RepositoryIdentity{ID: 1, FullName: name}, nil
	})))
	stores := append(engine.SettingStores(), instancehealth.SettingStores()...)
	engine.Register(f.mux)
	opvars.Register(f.mux, store, stores...)
	workstyle.Register(f.mux, store, engine, opvars.NewProjectSettings(store, stores...))
	f.project = f.created("/api/v1/projects", map[string]any{"name": "one", "repository": "owner/one"})
	f.worker = f.created(f.path("workers"), map[string]any{"name": "lead", "worker_type": "permanent"})
	f.manager, f.writer = f.grant("manager", "read", "write", "manage"), f.grant("writer", "read", "write")
	return f
}

func (f *fixture) path(rest string) string { return "/api/v1/projects/" + f.project + "/" + rest }

func (f *fixture) call(method, path, token string, body any) *httptest.ResponseRecorder {
	f.t.Helper()
	raw, err := json.Marshal(body)
	if err != nil {
		f.t.Fatal(err)
	}
	f.keys++
	r := httptest.NewRequest(method, path, bytes.NewReader(raw))
	r.Header.Set("Authorization", "Bearer "+token)
	r.Header.Set("X-FC-Instance", f.store.InstanceID())
	if f.worker != "" && !strings.HasSuffix(path, "/workers") {
		r.Header.Set("X-FC-Worker", f.worker)
	}
	r.Header.Set("Idempotency-Key", fmt.Sprintf("key-%d", f.keys))
	w := httptest.NewRecorder()
	f.mux.ServeHTTP(w, r)
	return w
}

func want[T any](f *fixture, w *httptest.ResponseRecorder, status int) T {
	f.t.Helper()
	var out T
	if w.Code != status {
		f.t.Fatalf("want %d, got %d %s", status, w.Code, w.Body.String())
	}
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		f.t.Fatal(err)
	}
	return out
}

func (f *fixture) created(path string, body any) string {
	f.t.Helper()
	return want[struct {
		ID string `json:"id"`
	}](f, f.call("POST", path, f.admin, body), 200).ID
}

func (f *fixture) grant(name string, permissions ...string) string {
	f.t.Helper()
	token := name + "-token-with-enough-length-0123456789"
	sum := sha256.Sum256([]byte(token))
	want[any](f, f.call("POST", f.path("credentials"), f.admin, map[string]any{"token_sha256": hex.EncodeToString(sum[:]), "any_worker": true, "permissions": permissions}), 200)
	return token
}

func (f *fixture) view(branch string) model.View {
	f.t.Helper()
	path := f.path("work-style")
	if branch != "" {
		path += "?branch=" + branch
	}
	return want[model.View](f, f.call("GET", path, f.writer, nil), 200)
}

func (f *fixture) save(request model.SetRequest) model.Receipt {
	f.t.Helper()
	request.Basis = f.view(request.Branch).Basis
	return want[model.Receipt](f, f.call("PUT", f.path("work-style"), f.manager, request), 200)
}

func (f *fixture) set(key, value string) {
	f.t.Helper()
	detail := want[settingsmodel.Detail](f, f.call("GET", f.path("settings/"+key), f.manager, nil), 200)
	want[any](f, f.call("PUT", f.path("settings/"+key), f.manager, map[string]any{"scope": "project", "value": value, "expected_revision": detail.Project.Revision}), 200)
}

func failure(f *fixture, w *httptest.ResponseRecorder, status int, code string) {
	f.t.Helper()
	if !strings.Contains(w.Body.String(), code) || w.Code != status {
		f.t.Fatalf("want %d %s, got %d %s", status, code, w.Code, w.Body.String())
	}
}

func edits(view model.View) map[string][2]string {
	out := map[string][2]string{}
	preset := model.SetRequest{Style: view.Current.Style, Amount: view.Current.Amount}.Values(view.Styles)
	for key, value := range preset {
		if now := view.Current.Values[key]; !model.Same(key, now, value) {
			out[key] = [2]string{value, now}
		}
	}
	return out
}

func TestEveryWayOfWorkingFillsInItsSettingsAndReadsBack(t *testing.T) {
	f := setup(t, "rabbit")
	before := f.view("")
	if before.Current.Style != model.Jobs || before.Reviews != model.ReviewsAvailable || before.Suggested != nil || before.Branch != "develop" {
		t.Fatalf("%+v", before)
	}
	if got := f.save(model.SetRequest{Style: model.Jobs}); len(got.Changed) != 0 || f.view("").Reviews != model.ReviewsAvailable {
		t.Fatal("jobs only set reviews up", got)
	}
	for _, style := range []string{model.Develop, model.Simple, model.Stacked, model.Develop} {
		for _, amount := range model.AmountIDs() {
			request := model.SetRequest{Style: style, Amount: amount}
			if style == model.Develop {
				request.Branch = "next"
			}
			f.save(request)
			view := f.view("")
			if view.Current.Style != style || view.Current.Amount != amount || len(edits(view)) != 0 || view.Reviews != model.ReviewsReady {
				t.Fatal(style, amount, view.Current, edits(view))
			}
			if again := f.save(request); len(again.Changed) != 0 {
				t.Fatal("an unchanged save wrote settings", again)
			}
		}
	}
	if got := f.save(model.SetRequest{Style: model.Jobs}); len(got.Changed) != 1 || got.Changed[0] != (model.Change{Key: settingsmodel.ReviewPaused, Before: "off", After: "on"}) {
		t.Fatal(got)
	}
	paused := f.view("")
	if paused.Current.Style != model.Jobs || paused.Current.Values[settingsmodel.IntegrationBranch] != "next" || paused.Branch != "next" {
		t.Fatalf("pausing changed other settings: %+v", paused.Current)
	}
	if got := f.save(model.SetRequest{Style: model.Develop, Amount: model.Thorough}); len(got.Changed) != 1 {
		t.Fatal("switching back changed more than the pause", got)
	}
}

// A project set up by hand, like the ones that existed before presets, is only
// described: reading never writes, and saving touches just what differs.
func TestExistingSettingsStayUntilSomeoneSaves(t *testing.T) {
	f := setup(t, "rabbit")
	f.save(model.SetRequest{Style: model.Develop, Amount: model.Thorough})
	f.set(settingsmodel.RequiredChannels, "hosted,cli")
	f.set(settingsmodel.WatchedBranches, "develop,main")
	f.set(settingsmodel.ReviewQueueSort, "manual")
	if left := edits(f.view("")); len(left) != 0 {
		t.Fatal("list order counted as a change", left)
	}
	f.set(settingsmodel.MaxReviewFiles, "80")
	f.set(settingsmodel.RoundDefaults, `{"hosted":{"minimum":1,"maximum":2},"cli":{"minimum":0,"maximum":5}}`)
	count := func() (n int) {
		if err := f.store.DB().QueryRowContext(t.Context(), `SELECT (SELECT COUNT(*) FROM review_execution_config)+(SELECT COUNT(*) FROM operator_variable_history)+(SELECT COUNT(*) FROM events)`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	start := count()
	view := f.view("")
	left := edits(view)
	if view.Current.Style != model.Develop || view.Current.Amount != model.Standard || len(left) != 2 || left[settingsmodel.MaxReviewFiles][1] != "80" || left[settingsmodel.RoundDefaults][1] == "" {
		t.Fatal(view.Current, left)
	}
	changes := map[string]string{}
	for key, value := range left {
		changes[key] = value[1]
	}
	if got := f.save(model.SetRequest{Style: model.Develop, Amount: model.Standard, Changes: changes}); len(got.Changed) != 0 || count() != start {
		t.Fatal("saving what is already there changed something", got)
	}
	f.set(settingsmodel.RoundDefaults, `{"hosted":{"minimum":2,"maximum":4},"cli":{"minimum":2,"maximum":5}}`)
	if got := f.view("").Current.Amount; got != model.Thorough {
		t.Fatal("two or more rounds of each kind read as", got)
	}
	f.set(settingsmodel.RoundDefaults, changes[settingsmodel.RoundDefaults])
	delete(changes, settingsmodel.MaxReviewFiles)
	if got := f.save(model.SetRequest{Style: model.Develop, Amount: model.Standard, Changes: changes}); len(got.Changed) != 1 || got.Changed[0].Key != settingsmodel.MaxReviewFiles {
		t.Fatal(got)
	}
}

// Watching develop without an integration branch is a stack of PRs with one
// setting of the project's own.
func TestAStackThatWatchesASecondBranchKeepsIt(t *testing.T) {
	f := setup(t, "rabbit")
	f.save(model.SetRequest{Style: model.Stacked, Amount: model.Thorough})
	f.set(settingsmodel.WatchedBranches, "main,develop")
	view := f.view("")
	left := edits(view)
	if view.Current.Style != model.Stacked || view.Current.Amount != model.Thorough || len(left) != 1 || left[settingsmodel.WatchedBranches][1] != "main,develop" {
		t.Fatal(view.Current, left)
	}
	if got := f.save(model.SetRequest{Style: model.Stacked, Amount: model.Thorough, Changes: map[string]string{settingsmodel.WatchedBranches: "main,develop"}}); len(got.Changed) != 0 {
		t.Fatal(got)
	}
}

func TestSaveNeedsTheShownSettingsAndPermission(t *testing.T) {
	f := setup(t, "rabbit")
	request := model.SetRequest{Style: model.Simple, Amount: model.Light, Basis: f.view("").Basis}
	if w := f.call("PUT", f.path("work-style"), f.writer, request); w.Code != 403 {
		t.Fatal("a writer saved a way of working", w.Code)
	}
	both := request
	both.Changes = map[string]string{settingsmodel.RoundSizeTiers: model.Amounts()[2].Values[settingsmodel.RoundSizeTiers]}
	failure(f, f.call("PUT", f.path("work-style"), f.manager, both), 400, "not both")
	if f.view("").Reviews != model.ReviewsAvailable {
		t.Fatal("a refused save left reviews set up")
	}
	main := request
	main.Style, main.Branch = model.Develop, "main"
	main.Basis = f.view("main").Basis
	failure(f, f.call("PUT", f.path("work-style"), f.manager, main), 400, "different branch")
	other := request
	other.Changes = map[string]string{settingsmodel.CoordinatorFeed: "on"}
	failure(f, f.call("PUT", f.path("work-style"), f.manager, other), 400, "validation_failed")
	want[any](f, f.call("PUT", f.path("work-style"), f.manager, request), 200)
	failure(f, f.call("PUT", f.path("work-style"), f.manager, request), 409, model.CodeChanged)
}

func TestReviewsAnOperatorMustConnectFirst(t *testing.T) {
	f := setup(t)
	view := f.view("")
	if view.Reviews != model.ReviewsUnavailable {
		t.Fatal(view.Reviews)
	}
	failure(f, f.call("PUT", f.path("work-style"), f.manager, model.SetRequest{Style: model.Simple, Amount: model.Light, Basis: view.Basis}), 409, model.CodeUnavailable)
	f.save(model.SetRequest{Style: model.Jobs})
}

func TestSuggestionComesFromTheRepository(t *testing.T) {
	for want, shape := range map[string]reviewprovider.WorkingShape{
		model.Develop: {MainBranch: "trunk", DevelopBranch: "dev", StackedPulls: true, AllPulls: true},
		model.Stacked: {MainBranch: "trunk", StackedPulls: true},
		model.Simple:  {MainBranch: "trunk", AllPulls: true},
		"":            {MainBranch: "trunk"},
	} {
		f := setup(t, "rabbit")
		*f.shapes = shapes{shape: shape}
		view := f.view("")
		got := ""
		if view.Suggested != nil {
			got = view.Suggested.Style
		}
		if got != want || view.MainBranch != "trunk" || shape.DevelopBranch != "" && view.Branch != "dev" {
			t.Fatalf("%q: %+v", want, view)
		}
		if rules := view.Styles[1].Rules; !strings.Contains(rules, "from trunk") {
			t.Fatal(rules)
		}
	}
}
