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
