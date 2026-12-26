package cli

import (
	"context"
	"testing"

	"github.com/FireController-FireDevOps/FireController/internal/client"
)

type testHealthIssueListReader struct {
	calls  int
	all    bool
	limit  int
	paged  bool
	cursor string
}

func (r *testHealthIssueListReader) HealthIssues(_ context.Context, all bool, limit int) (client.HealthIssueList, error) {
	r.calls++
	r.all, r.limit = all, limit
	return client.HealthIssueList{}, nil
}

func (r *testHealthIssueListReader) HealthIssuesPage(_ context.Context, all bool, limit int, token string) (client.HealthIssueList, error) {
	r.calls++
	r.all, r.limit, r.paged, r.cursor = all, limit, true, token
	return client.HealthIssueList{Page: &client.HealthIssuePage{HasMore: true, NextCursor: "next.synthetic"}}, nil
}

func TestHealthListExplicitPages(t *testing.T) {
	for _, tc := range []struct {
		name   string
		args   []string
		paged  bool
		cursor string
	}{
		{"legacy", nil, false, ""},
		{"first page", []string{"--page"}, true, ""},
		{"continuation", []string{"--cursor", "synthetic.token"}, true, "synthetic.token"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			in, ok := parseHealth("list", append([]string{"--all", "--limit", "3"}, tc.args...))
			if !ok {
				t.Fatal("ordinary health list command was not parsed")
			}
			reader := &testHealthIssueListReader{}
			got, err := readHealthIssueList(t.Context(), reader, in)
			if err != nil || reader.calls != 1 || !reader.all || reader.limit != 3 || reader.paged != tc.paged || reader.cursor != tc.cursor {
				t.Fatalf("read=%#v err=%v", reader, err)
			}
			if (got.Page != nil) != tc.paged || tc.paged && got.Page.NextCursor != "next.synthetic" {
				t.Fatalf("pagination metadata lost: %#v", got)
			}
		})
	}
	for _, args := range [][]string{{"--cursor"}, {"--cursor="}, {"--page", "--cursor", "synthetic.token"}} {
		if _, ok := parseHealth("list", args); ok {
			t.Fatalf("ambiguous page request accepted: %q", args)
		}
	}
}
