package reviewprovider

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// The resync reapplies the same base branch once per exact pair within the
// spacing, and the ancestry read decides containment from behind_by.
func TestResyncPullBaseWritesSameBaseOncePerPair(t *testing.T) {
	head, parent := strings.Repeat("a", 40), strings.Repeat("c", 40)
	var patches []string
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/repos/owner/resync/compare/"+parent+"..."+head:
			_, _ = w.Write([]byte(`{"status":"ahead","behind_by":0,"ahead_by":3}`))
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/repos/owner/resync/compare/"):
			_, _ = w.Write([]byte(`{"status":"diverged","behind_by":2,"ahead_by":3}`))
		case r.Method == http.MethodPatch && r.URL.Path == "/repos/owner/resync/pulls/7":
			body, _ := io.ReadAll(r.Body)
			patches = append(patches, string(body))
			_, _ = w.Write([]byte(`{"title":"t","number":7,"state":"open","merged":false,"changed_files":4,"head":{"sha":"` + head + `","ref":"child","repo":{"id":5,"full_name":"owner/resync","default_branch":"main","private":false}},"base":{"sha":"` + parent + `","ref":"parent","repo":{"id":5,"full_name":"owner/resync","default_branch":"main","private":false}}}`))
		default:
			t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer s.Close()
	g := testGitHub(s, "synthetic-secret")
	if ok, err := g.ContainsCommit(t.Context(), "owner/resync", parent, head); err != nil || !ok {
		t.Fatal(ok, err)
	}
	if ok, err := g.ContainsCommit(t.Context(), "owner/resync", strings.Repeat("e", 40), head); err != nil || ok {
		t.Fatal(ok, err)
	}
	pull, written, err := g.ResyncPullBase(t.Context(), "owner/resync", 7, "parent", head, parent)
	if err != nil || !written || pull.BaseSHA != parent || pull.BaseRef != "parent" || len(patches) != 1 || patches[0] != `{"base":"parent"}` {
		t.Fatal(pull, written, err, patches)
	}
	if _, written, err := g.ResyncPullBase(t.Context(), "owner/resync", 7, "parent", head, parent); err != nil || written || len(patches) != 1 {
		t.Fatal("repeat pair wrote again", written, err, patches)
	}
}

// A workflow dispatch posts the ref and inputs and accepts GitHub's empty 204.
func TestDispatchWorkflowAcceptsNoContent(t *testing.T) {
	var bodies []string
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/repos/owner/repo/actions/workflows/contains-head.yml/dispatches" {
			t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
		}
		body, _ := io.ReadAll(r.Body)
		bodies = append(bodies, string(body))
		if len(bodies) > 1 {
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`{"message":"Resource not accessible by integration"}`))
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	defer s.Close()
	g := testGitHub(s, "synthetic-secret")
	if err := g.DispatchWorkflow(t.Context(), "owner/repo", "contains-head.yml", "develop", map[string]string{"pull": "7"}); err != nil {
		t.Fatal(err)
	}
	if len(bodies) != 1 || bodies[0] != `{"ref":"develop","inputs":{"pull":"7"}}` {
		t.Fatal(bodies)
	}
	if err := g.DispatchWorkflow(t.Context(), "owner/repo", "contains-head.yml", "develop", nil); err == nil {
		t.Fatal("a refused dispatch must fail")
	}
	if err := g.DispatchWorkflow(t.Context(), "owner/repo", "../x.yml", "develop", nil); err == nil || len(bodies) != 2 {
		t.Fatal("a path in the workflow name must be refused before any request", err)
	}
}
