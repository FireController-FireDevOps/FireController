package reviewprovider

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// Resolving a finding's conversation resolves exactly its own open thread
// and never posts in it (a CodeRabbit thread reply costs a chat message); an
// already resolved thread, a missing thread or a closed PR writes nothing.
func TestResolveCommentThreadResolvesOnlyItsOpenThreadWithoutReplying(t *testing.T) {
	for name, c := range map[string]struct {
		state, resolved string
		comment         int64
		want            bool
		writes          []string
	}{
		"large comment":  {"OPEN", "false", 2147483648, true, []string{"resolve"}},
		"open thread":    {"OPEN", "false", 77, true, []string{"resolve"}},
		"already done":   {"OPEN", "true", 77, false, nil},
		"no such thread": {"OPEN", "false", 78, false, nil},
		"merged pull":    {"MERGED", "false", 77, false, nil},
	} {
		t.Run(name, func(t *testing.T) {
			var writes []string
			s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				body, _ := io.ReadAll(r.Body)
				switch {
				case r.URL.Path == "/graphql" && strings.Contains(string(body), "resolveReviewThread"):
					thread := "PRRT_77"
					if c.comment == 2147483648 {
						thread = "PRRT_12"
					}
					if !strings.Contains(string(body), `"thread":"`+thread+`"`) {
						t.Errorf("resolve body %s", body)
					}
					writes = append(writes, "resolve")
					_, _ = w.Write([]byte(`{"data":{"resolveReviewThread":{"thread":{"isResolved":true}}}}`))
				case r.URL.Path == "/graphql":
					if !strings.Contains(string(body), "fullDatabaseId") {
						t.Error("missing full comment ID")
					}
					_, _ = w.Write([]byte(`{"data":{"repository":{"pullRequest":{"state":"` + c.state + `","reviewThreads":{"nodes":[{"id":"PRRT_12","isResolved":false,"comments":{"nodes":[{"fullDatabaseId":"2147483648"}]}},{"id":"PRRT_77","isResolved":` + c.resolved + `,"comments":{"nodes":[{"fullDatabaseId":"77"}]}}],"pageInfo":{"hasNextPage":false,"endCursor":"c1"}}}}}}`))
				default:
					t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
					w.WriteHeader(http.StatusNotFound)
				}
			}))
			defer s.Close()
			got, err := testGitHub(s, "synthetic-secret").ResolveCommentThread(t.Context(), "owner/repo", 7, c.comment)
			if err != nil || got != c.want || strings.Join(writes, ",") != strings.Join(c.writes, ",") {
				t.Fatal(got, err, writes)
			}
		})
	}
}

// The sweep reads a PR's threads once and resolves only the unresolved ones
// it names; a closed PR writes nothing.
func TestResolveCommentThreadsResolvesNamedOpenThreadsInOneRead(t *testing.T) {
	for name, c := range map[string]struct {
		state  string
		want   int
		writes string
	}{"open": {"OPEN", 2, "PRRT_12,PRRT_77"}, "merged": {"MERGED", 0, ""}} {
		t.Run(name, func(t *testing.T) {
			var writes []string
			reads := 0
			s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				body, _ := io.ReadAll(r.Body)
				switch {
				case strings.Contains(string(body), "resolveReviewThread"):
					for _, id := range []string{"PRRT_12", "PRRT_77", "PRRT_88", "PRRT_99"} {
						if strings.Contains(string(body), `"thread":"`+id+`"`) {
							writes = append(writes, id)
						}
					}
					_, _ = w.Write([]byte(`{"data":{"resolveReviewThread":{"thread":{"isResolved":true}}}}`))
				default:
					reads++
					if !strings.Contains(string(body), "fullDatabaseId") {
						t.Error("missing full comment ID")
					}
					_, _ = w.Write([]byte(`{"data":{"repository":{"pullRequest":{"state":"` + c.state + `","reviewThreads":{"nodes":[{"id":"PRRT_12","isResolved":false,"comments":{"nodes":[{"fullDatabaseId":"2147483648"}]}},{"id":"PRRT_77","isResolved":false,"comments":{"nodes":[{"fullDatabaseId":"77"}]}},{"id":"PRRT_88","isResolved":true,"comments":{"nodes":[{"fullDatabaseId":"88"}]}},{"id":"PRRT_99","isResolved":false,"comments":{"nodes":[{"fullDatabaseId":"99"}]}}],"pageInfo":{"hasNextPage":false,"endCursor":"c1"}}}}}}`))
				}
			}))
			defer s.Close()
			got, err := testGitHub(s, "synthetic-secret").ResolveCommentThreads(t.Context(), "owner/repo", 7, []int64{12, 77, 88, 5, 2147483648})
			if err != nil || got != c.want || reads != 1 || strings.Join(writes, ",") != c.writes {
				t.Fatal(got, err, reads, writes)
			}
		})
	}
}
