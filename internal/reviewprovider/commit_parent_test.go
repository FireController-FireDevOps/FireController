package reviewprovider

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestFirstParentRequiresExplicitAncestry(t *testing.T) {
	sha, parent := strings.Repeat("a", 40), strings.Repeat("b", 40)
	for name, tc := range map[string]struct {
		fields, want string
		invalid      bool
	}{
		"missing": {"", "", true},
		"null":    {`,"parents":null`, "", true},
		"root":    {`,"parents":[]`, "", false},
		"merge":   {`,"parents":[{"sha":"` + parent + `"},{"sha":"` + strings.Repeat("c", 40) + `"}]`, parent, false},
	} {
		t.Run(name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				_, _ = w.Write([]byte(`{"sha":"` + sha + `"` + tc.fields + "}"))
			}))
			defer server.Close()
			got, err := testGitHub(server, "token").FirstParent(t.Context(), "owner/repo", sha)
			if (err != nil) != tc.invalid || got != tc.want {
				t.Fatal(got, err)
			}
		})
	}
}

func TestFirstParentCommitIdentityIgnoresHexCase(t *testing.T) {
	sha, parent := strings.Repeat("a", 40), strings.Repeat("b", 40)
	for _, tc := range []struct {
		name, requested, returned, want string
	}{
		{"uppercase request", strings.ToUpper(sha), sha, parent},
		{"uppercase response", sha, strings.ToUpper(sha), parent},
		{"different commit", strings.ToUpper(sha), strings.Repeat("c", 40), ""},
		{"malformed commit", sha, "invalid", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if want := "/repos/owner/repo/git/commits/" + tc.requested; r.URL.Path != want {
					t.Errorf("request path %q, want %q", r.URL.Path, want)
				}
				_, _ = w.Write([]byte(`{"sha":"` + tc.returned + `","parents":[{"sha":"` + parent + `"}]}`))
			}))
			defer server.Close()
			got, err := testGitHub(server, "token").FirstParent(t.Context(), "owner/repo", tc.requested)
			if got != tc.want || (err != nil) != (tc.want == "") {
				t.Fatal(got, err)
			}
		})
	}
}
