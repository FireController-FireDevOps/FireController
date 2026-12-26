package instancehealth_test

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/FireController-FireDevOps/FireController/internal/instancehealth"
	"github.com/FireController-FireDevOps/FireController/internal/reviewprovider"
)

type syntheticRosterReader struct {
	fakeBranches
	beforeResult func()
	state        string
}

func (r *syntheticRosterReader) CIResults(_ context.Context, repo, head string) (reviewprovider.CIResultInventory, error) {
	if r.beforeResult != nil {
		r.beforeResult()
	}
	return reviewprovider.CIResultInventory{Repository: repo, HeadSHA: head, Statuses: []reviewprovider.CICommitStatus{{ID: 1, Context: "Fixture validation", State: r.state}}}, nil
}

// The roster fixture has external status results and no Actions runs.
func (r *syntheticRosterReader) ActionsRunsForHead(_ context.Context, repo string, repoID int64, head string) (reviewprovider.ActionsHeadInventory, error) {
	return reviewprovider.ActionsHeadInventory{Repository: repo, RepositoryID: repoID, HeadSHA: head}, nil
}

func TestWatchedBranchRosterLocalStateBarrier(t *testing.T) {
	f := setup(t)
	create := func(n string) string {
		return f.create("/api/v1/projects", map[string]any{"name": n, "repository": "example/" + strings.ToLower(n), "watched_branches": []string{"main"}})
	}
	a, b := create("Alpha"), create("Beta")
	ar := &syntheticRosterReader{fakeBranches: fakeBranches{heads: map[string]string{"main": strings.Repeat("a", 40)}}, state: "failure"}
	br := &syntheticRosterReader{fakeBranches: fakeBranches{heads: map[string]string{"main": strings.Repeat("b", 40)}}, state: "failure"}
	writes := func(q string, args ...any) {
		t.Helper()
		if _, err := f.store.DB().Exec(q, args...); err != nil {
			t.Fatal(err)
		}
	}
	state := func(project string) (string, int) {
		t.Helper()
		var raw string
		var open int
		err := f.store.DB().QueryRow(`SELECT coalesce((SELECT value FROM metadata WHERE key=?),''),
   (SELECT count(*) FROM instance_health_issues WHERE subject=? AND state='open' AND kind='branch_ci_failed')`, "instance_health:branch_ci:"+project+" main", project+" main").Scan(&raw, &open)
		if err != nil {
			t.Fatal(err)
		}
		return raw, open
	}
	m := instancehealth.New(f.store, instancehealth.Config{DataDir: f.dir, BranchCI: func(_ context.Context, p string) instancehealth.BranchCIReader {
		switch p {
		case a:
			return ar
		case b:
			return br
		}
		return nil
	}, Report: func(error) {}})
	check := func() {
		t.Helper()
		if err := m.Check(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	check()
	oldA, oldN := state(a)
	if oldA == "" || oldN != 1 {
		t.Fatal("missing initial alert")
	}
	writes("UPDATE project_watched_branches SET branches_json='malformed' WHERE project_id=?", a)
	ar.state = "success"
	br.state = "success"
	check()
	if got, n := state(a); got != oldA || n != 1 {
		t.Fatal("unreadable owner was cleared")
	}
	if got, n := state(b); !strings.Contains(got, strings.Repeat("b", 40)) || n != 0 {
		t.Fatal("valid peer did not settle")
	}
	writes("UPDATE project_watched_branches SET branches_json='[\"main\"]',revision=revision+1 WHERE project_id=?", a)
	ar.beforeResult = func() { writes("UPDATE project_watched_branches SET revision=revision+1 WHERE project_id=?", a) }
	br.state = "failure"
	br.beforeResult = func() { writes("UPDATE project_watched_branches SET branches_json='malformed' WHERE project_id=?", b) }
	check()
	if got, n := state(a); got != oldA || n != 1 {
		t.Fatal("revision drift cleared issue or metadata")
	}
	if _, n := state(b); n != 0 {
		t.Fatal("writer-side corruption opened a stale issue")
	}
	for i := 0; i < 101; i++ {
		id := fmt.Sprintf("fixture_roster_%03d", i)
		writes("INSERT INTO projects(id,name,repository,github_repository_id) VALUES(?,?,?,?)", id, id, "example/"+id, 1000+i)
		writes(`INSERT INTO project_watched_branches(project_id,branches_json,revision,actor_id,updated_at)
   VALUES(?,'["main"]',1,'fixture','2026-12-15T00:00:00Z')`, id)
	}
	calls := 0
	ar.beforeResult = func() { calls++ }
	check()
	if got, n := state(a); got != oldA || n != 1 || calls != 0 {
		t.Fatal("overflow did not hold before source reads")
	}
}
