package instancehealth

import (
	"github.com/FireController-FireDevOps/FireController/internal/core"
	"strings"
	"testing"
)

func TestBranchWriteFencePreservesAmbiguousLegacySubject(t *testing.T) {
	long := strings.Repeat("project", 25)
	a := core.ProjectBranchWatch{ProjectID: "stable", Repository: "example/stable", RepositoryID: 10, Revision: 1, Branches: []string{"main"}}
	b := core.ProjectBranchWatch{ProjectID: "moving", Repository: "example/moving", RepositoryID: 11, Revision: 2, Branches: []string{"main"}}
	next := b
	next.RepositoryID = 19
	current, held := branchWriteFence([]core.ProjectBranchWatch{a, b}, []core.ProjectBranchWatch{a, next}, map[string]bool{long: true}, nil)
	if !current["stable main"] || heldBranchSubject("stable main", held) || !heldBranchSubject("moving main", held) || !heldBranchSubject(short(long+" main", 160), held) || heldBranchSubject(strings.Repeat("other", 32), held) {
		t.Fatal("incorrect stable or conservative held classification")
	}
}
