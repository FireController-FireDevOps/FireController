package reviewprovider

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestWorkingShapeReadsBranchesAndStacks(t *testing.T) {
	const mainHead = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	const developHead = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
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
		"comparison missing": {"404", "[]", "", WorkingShape{}},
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
				case "/repos/owner/one/branches/master":
					fmt.Fprintf(w, `{"name":"master","commit":{"sha":%q}}`, mainHead)
				case "/repos/owner/one/branches/develop":
					if tc.ahead == "" {
						w.WriteHeader(http.StatusNotFound)
						return
					}
					fmt.Fprintf(w, `{"name":"develop","commit":{"sha":%q}}`, developHead)
				case "/repos/owner/one/compare/" + mainHead + "..." + developHead:
					if r.URL.Query().Get("page") != "2" || r.URL.Query().Get("per_page") != "1" {
						t.Error("the comparison would carry its files")
					}
					if tc.ahead == "404" {
						w.WriteHeader(http.StatusNotFound)
						return
					}
					_, _ = w.Write([]byte(tc.ahead))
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

func TestWorkingShapeSkipsTagOnlyDevelopmentName(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/repositories/7":
			_, _ = w.Write([]byte(`{"id":7,"full_name":"owner/one","default_branch":"master"}`))
		case "/repos/owner/one/branches/develop", "/repos/owner/one/branches/dev", "/repos/owner/one/branches/development":
			w.WriteHeader(http.StatusNotFound)
		case "/repos/owner/one/compare/master...develop":
			// GitHub comparison also accepts tags; this name has an ahead tag but no branch.
			t.Error("the tag-only development name must not be compared")
			_, _ = w.Write([]byte(`{"ahead_by":5}`))
		case "/repos/owner/one/pulls":
			_, _ = w.Write([]byte(`[]`))
		default:
			t.Errorf("unexpected request %s", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer upstream.Close()
	got, err := testGitHub(upstream, "token").ReadWorkingShape(t.Context(), 7)
	if err != nil || got != (WorkingShape{MainBranch: "master", AllPulls: true}) {
		t.Fatalf("got %+v, %v", got, err)
	}
}

func TestWorkingShapePreservesBranchLookupPressure(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/repositories/7":
			_, _ = w.Write([]byte(`{"id":7,"full_name":"owner/one","default_branch":"master"}`))
		case "/repos/owner/one/branches/develop":
			w.Header().Set("Retry-After", "60")
			w.WriteHeader(http.StatusTooManyRequests)
		default:
			t.Errorf("unexpected request after branch pressure: %s", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer upstream.Close()
	got, err := testGitHub(upstream, "token").ReadWorkingShape(t.Context(), 7)
	var failure *Error
	if got != (WorkingShape{}) || !errors.As(err, &failure) || failure.Status != http.StatusTooManyRequests || failure.RetryAfterSeconds != 60 {
		t.Fatalf("got %+v, %v", got, err)
	}
}
