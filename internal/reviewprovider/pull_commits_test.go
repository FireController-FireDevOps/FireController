package reviewprovider

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestPullCommitsRefusesInconsistentInventoryEndingAtHead(t *testing.T) {
	head := strings.Repeat("a", 40)
	row := `{"sha":"` + head + `","commit":{"verification":{"verified":true}},"author":{"id":4},"committer":{"id":4}}`
	for _, tc := range []struct {
		name, rows string
		more, ok   bool
	}{
		{"complete", row, false, true},
		{"overlap", row + "," + row, false, false},
		{"short nonterminal page", row, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if tc.more {
					w.Header().Set("Link", "<http://"+r.Host+r.URL.Path+`?per_page=100&page=2>; rel="next"`)
				}
				_, _ = w.Write([]byte("[" + tc.rows + "]"))
			}))
			defer server.Close()
			g := testGitHub(server, "synthetic-secret")
			got, err := g.PullCommits(t.Context(), Repository{ID: 1, FullName: "owner/repo"}, 2, head)
			if (err == nil) != tc.ok || tc.ok && (len(got) != 1 || got[0].SHA != head || !got[0].Verified) {
				t.Fatalf("commits=%+v err=%v", got, err)
			}
		})
	}
}
