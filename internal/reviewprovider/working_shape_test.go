package reviewprovider

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestWorkingShapeReadsBranchesAndStacks(t *testing.T) {
	const repository = `{"id":7,"full_name":"owner/one","default_branch":"master"}`
	pull := func(head, base, repo string) string {
		return `{"head":{"ref":"` + head + `","repo":{"id":` + repo + `}},"base":{"ref":"` + base + `"}}`
	}
	for name, tc := range map[string]struct {
		ahead, pulls, link string
		want               WorkingShape
	}{
		"empty":              {"", "[]", "", WorkingShape{MainBranch: "master", AllPulls: true}},
		"null":               {"", "null", "", WorkingShape{}},
		"missing ahead":      {`{}`, `[]`, ``, WorkingShape{}},
		"null ahead":         {`{"ahead_by":null}`, `[]`, ``, WorkingShape{}},
		"negative ahead":     {`{"ahead_by":-1}`, `[]`, ``, WorkingShape{}},
		"empty pull":         {``, `[{}]`, ``, WorkingShape{}},
		"missing head":       {``, `[{"base":{"ref":"master"}}]`, ``, WorkingShape{}},
		"missing base":       {``, `[{"head":{"ref":"fix","repo":{"id":7}}}]`, ``, WorkingShape{}},
		"missing head ref":   {``, `[{"head":{"repo":{"id":7}},"base":{"ref":"master"}}]`, ``, WorkingShape{}},
		"missing base ref":   {``, `[{"head":{"ref":"fix","repo":{"id":7}},"base":{}}]`, ``, WorkingShape{}},
		"invalid head ref":   {``, `[{"head":{"ref":"bad..ref","repo":{"id":7}},"base":{"ref":"master"}}]`, ``, WorkingShape{}},
		"invalid base ref":   {``, `[{"head":{"ref":"fix","repo":{"id":7}},"base":{"ref":""}}]`, ``, WorkingShape{}},
		"missing head repo":  {``, `[{"head":{"ref":"fix"},"base":{"ref":"master"}}]`, ``, WorkingShape{}},
		"missing repo id":    {``, `[{"head":{"ref":"fix","repo":{}},"base":{"ref":"master"}}]`, ``, WorkingShape{}},
		"zero repo id":       {``, `[{"head":{"ref":"fix","repo":{"id":0}},"base":{"ref":"master"}}]`, ``, WorkingShape{}},
		"negative repo id":   {``, `[{"head":{"ref":"fix","repo":{"id":-1}},"base":{"ref":"master"}}]`, ``, WorkingShape{}},
		"nullable head repo": {``, `[{"head":{"ref":"fix","repo":null},"base":{"ref":"master"}},{"head":{"ref":"other","repo":{"id":7}},"base":{"ref":"fix"}}]`, ``, WorkingShape{MainBranch: "master", AllPulls: true}},
		"malformed link":     {"", "[]", "bad", WorkingShape{}},
		"another page":       {"", "[]", "<page2>; rel=next", WorkingShape{MainBranch: "master"}},
		"plain":              {`{"ahead_by":0}`, `[` + pull("fix", "master", "7") + `]`, "", WorkingShape{MainBranch: "master", AllPulls: true}},
		"develop ahead":      {`{"ahead_by":3}`, `[` + pull("develop", "master", "7") + `,` + pull("fix", "develop", "7") + `]`, "", WorkingShape{MainBranch: "master", DevelopBranch: "develop", AllPulls: true}},
		"stack":              {"", `[` + pull("a", "master", "7") + `,` + pull("b", "a", "7") + `]`, "", WorkingShape{MainBranch: "master", StackedPulls: true, AllPulls: true}},
		"a fork is no stack": {"", `[` + pull("a", "master", "8") + `,` + pull("b", "a", "7") + `]`, `<x>; rel="next"`, WorkingShape{MainBranch: "master"}},
	} {
		t.Run(name, func(t *testing.T) {
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				switch r.URL.Path {
				case "/repositories/7":
					_, _ = w.Write([]byte(repository))
				case "/repos/owner/one/compare/master...develop":
					if r.URL.Query().Get("page") != "2" {
						t.Error("the comparison would carry its files")
					}
					if tc.ahead != "" {
						_, _ = w.Write([]byte(tc.ahead))
						return
					}
					w.WriteHeader(http.StatusNotFound)
				case "/repos/owner/one/pulls":
					if tc.link != "" {
						w.Header().Add("Link", `<last>; rel="last"`)
						w.Header().Add("Link", tc.link)
					}
					_, _ = w.Write([]byte(tc.pulls))
				default:
					w.WriteHeader(http.StatusNotFound)
				}
			}))
			defer upstream.Close()
			got, err := testGitHub(upstream, "token").ReadWorkingShape(t.Context(), 7)
			if (err != nil) != (tc.want == WorkingShape{}) || got != tc.want {
				t.Fatalf("got %+v, %v", got, err)
			}
		})
	}
}
