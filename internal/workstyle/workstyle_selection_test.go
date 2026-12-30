package workstyle

import (
	"github.com/FireController-FireDevOps/FireController/internal/reviewprovider"
	"github.com/FireController-FireDevOps/FireController/internal/settingsmodel"
	model "github.com/FireController-FireDevOps/FireController/internal/workstylemodel"
	"testing"
)

func TestWorkStyleSuggestsOnlyObservedShape(t *testing.T) {
	s := reviewprovider.WorkingShape{MainBranch: "trunk", DevelopBranch: "next", StackedPulls: true}
	if suggest(s, false) != nil || suggest(s, true).Style != model.Develop {
		t.Fatal(s)
	}
	values := map[string]string{settingsmodel.IntegrationBranch: "integration", settingsmodel.WatchedBranches: "integration, main"}
	if mainBranch(s, values) != "trunk" || pushBranch("", s, values) != "integration" || pushBranch("topic", s, values) != "topic" {
		t.Fatal(s)
	}
	s.MainBranch, s.DevelopBranch = "", ""
	if mainBranch(s, values) != "main" || suggest(s, true).Style != model.Stacked {
		t.Fatal(s)
	}
	s.StackedPulls = false
	if suggest(s, true) != nil {
		t.Fatal("incomplete list misclassified")
	}
	s.AllPulls = true
	if suggest(s, true).Style != model.Simple {
		t.Fatal(s)
	}
}
