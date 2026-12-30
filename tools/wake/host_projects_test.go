package main

import (
	"context"
	"github.com/FireController-FireDevOps/FireController/internal/client"
	"testing"
)

type projectPages int

func (p projectPages) ListProjects(_ context.Context, _ bool, opts client.PageOptions) (client.ProjectList, error) {
	next := opts.Cursor
	if p == 1 {
		next += "x"
	}
	return client.ProjectList{Items: []client.ProjectSummary{{ID: "p1"}}, Cursor: next, HasMore: true}, nil
}
func TestHostProjectListDoesNotReturnPartialResults(t *testing.T) {
	for _, p := range []projectPages{0, 1} {
		if got, err := listHostWakeProjects(t.Context(), p); err == nil || len(got) != 0 {
			t.Fatal(got, err)
		}
	}
}
