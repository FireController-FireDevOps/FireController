package reviewexec

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
)

// A ready front is not a promise of automatic selection. The read separates
// lanes planning will pick from ones it already consumed or never runs.
func TestNextReviewsReadySelectionDistinguishesAutomaticRetainedAndManual(t *testing.T) {
	f := nextReviewFixture(t)
	reader := &refreshTestReader{}
	nextReviewClose(t, f, 2, "cli", "front-selection-close-cli-two")
	expected := int64(99)
	r, _ := selectionEnqueue(t, f, "front-selection-cli", "cli", &expected)
	selectionNext(t, f, reader)
	cli := nextReviewChannel(t, nextReviewRead(t, f), "cli")
	if cli.State != "ready" || cli.PullNumber != 4 || cli.Selection != "manual" {
		t.Fatal("automatic-off lane should be ready to request", cli)
	}
	laneSelectionMatches(t, f, 4, "manual")
	if hosted := nextReviewChannel(t, nextReviewRead(t, f), "hosted"); hosted.State == "ready" && hosted.Selection != "manual" {
		t.Fatal("hosted lane should follow its own automatic setting", hosted)
	}
	schedulingCLIEnable(t, f, 0, true)
	if cli = nextReviewChannel(t, nextReviewRead(t, f), "cli"); cli.State != "ready" || cli.Selection != "automatic" {
		t.Fatal("enabled automatic lane should be up next", cli)
	}
	laneSelectionMatches(t, f, 4, "automatic")
	// An earlier automatic selection on this exact PR state consumes the intent.
	retainCLISelection(t, f, r.ID, 4)
	if cli = nextReviewChannel(t, nextReviewRead(t, f), "cli"); cli.State != "ready" || cli.Selection != "retained" {
		t.Fatal("consumed automatic intent should not read as up next", cli)
	}
	laneSelectionMatches(t, f, 4, "retained")
}

// The lane diagnostic reports the browser front's selection only on explicit
// opt-in, so strict older clients keep reading the original shape.
func laneSelectionMatches(t *testing.T, f *attemptFixture, pull int64, want string) {
	t.Helper()
	scope := selectionScope(t, f, attemptProject, f.writer, "read")
	selection := func(out LaneDiagnostic) string {
		for _, c := range out.Candidates {
			if c.PullNumber == pull {
				if c.LocalState != "locally_ready" {
					t.Fatal("candidate not locally ready", c)
				}
				return c.Selection
			}
		}
		t.Fatal("missing candidate", pull)
		return ""
	}
	plain, err := f.e.ReadLaneDiagnostic(t.Context(), scope, "cli")
	if err != nil || selection(plain) != "" {
		t.Fatal("default diagnostic gained selection", plain, err)
	}
	opted, err := f.e.ReadLaneDiagnosticSelection(t.Context(), scope, "cli")
	if err != nil || selection(opted) != want {
		t.Fatal("opt-in diagnostic selection", want, opted, err)
	}
	mux := http.NewServeMux()
	f.e.Register(mux)
	path := "/api/v1/projects/" + attemptProject + "/reviews/lanes/cli/diagnostics"
	w := runHTTPCall(t, f, mux, "GET", path, "", "", "")
	if w.Code != 200 || strings.Contains(w.Body.String(), `"selection"`) {
		t.Fatal("default HTTP shape changed", w.Code, w.Body.String())
	}
	w = runHTTPCall(t, f, mux, "GET", path+"?include_selection=true", "", "", "")
	var out LaneDiagnostic
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &out) != nil || selection(out) != want {
		t.Fatal("opt-in HTTP selection", w.Code, w.Body.String())
	}
	for _, query := range []string{"?include_selection=false", "?include_selection=true&include_selection=true"} {
		if w = runHTTPCall(t, f, mux, "GET", path+query, "", "", ""); w.Code != 400 {
			t.Fatal("bad opt-in accepted", query, w.Code)
		}
	}
}

// Only the lane settings are shared. A pending operation, a prior matching
// selection and a fresh pull must keep their own results in one snapshot.
func TestLaneDiagnosticSelectionPerPull(t *testing.T) {
	f := schedulingFixtureWithQueue(t, []int64{2, 4, 6})
	laneDiagnosticFrame(t, f, "cli", []SourcePlan{laneDiagnosticPlan(2), laneDiagnosticPlan(4), laneDiagnosticPlan(6)})
	f.enqueue(t, attemptProject, "pending-two", "cli", 2, 1)
	r, _ := selectionEnqueue(t, f, "prior-four", "cli", nil)
	schedulingCLIEnable(t, f, 0, true)
	retainCLISelection(t, f, r.ID, 4)
	scope := selectionScope(t, f, attemptProject, f.reader, "read")
	out, err := f.e.ReadLaneDiagnosticSelection(t.Context(), scope, "cli")
	if err != nil || len(out.Candidates) != 3 {
		t.Fatal(out, err)
	}
	for i, want := range []string{"", "retained", "automatic"} {
		if c := out.Candidates[i]; c.LocalState != "locally_ready" || c.Selection != want {
			t.Fatalf("pull %d: got %s selection %q, want locally ready with %q", c.PullNumber, c.LocalState, c.Selection, want)
		}
	}

	// A previous selection alone is insufficient once a digested fact changes.
	schedulingPause(t, f, 4, 0, true)
	schedulingPause(t, f, 4, 1, false)
	out, err = f.e.ReadLaneDiagnosticSelection(t.Context(), scope, "cli")
	if err != nil || len(out.Candidates) != 3 || out.Candidates[1].Selection != "automatic" {
		t.Fatal("resumed PR reused a stale selection", out, err)
	}
}

func retainCLISelection(t *testing.T, f *attemptFixture, id string, pull int64) {
	t.Helper()
	if err := f.store.BackgroundWrite(t.Context(), func(ctx context.Context, tx *sql.Tx) error {
		basis, err := automaticPullBasisChannel(ctx, tx, attemptProject, pull, "cli")
		if err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO review_automatic_selections(selection_id,project_id,scheduling_revision,basis_sha256,pull_number,pull_basis_sha256,actor_id,worker_id,credential_id) VALUES(?,?,1,?,?,?,'actor','selection-worker','credential')`, id, attemptProject, basis, pull, basis)
		return err
	}); err != nil {
		t.Fatal(err)
	}
}
