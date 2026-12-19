package reviewprovider

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

func TestPullMergeGraphQLPinsAndClassifiesActions(t *testing.T) {
	for _, tc := range []struct {
		name, action, mutation, method, refusal, code string
		merge, squash, rebase, partial                bool
	}{
		{name: "arm prefers merge", action: "enable", mutation: "enablePullRequestAutoMerge", method: "MERGE", merge: true, squash: true, rebase: true},
		{name: "direct squash", action: "merge", mutation: "mergePullRequest", method: "SQUASH", squash: true, rebase: true},
		{name: "rebase only", action: "merge", mutation: "mergePullRequest", method: "REBASE", rebase: true},
		{name: "disarm", action: "disable", mutation: "disablePullRequestAutoMerge"},
		{name: "already clean", action: "enable", mutation: "enablePullRequestAutoMerge", merge: true, method: "MERGE", refusal: "Pull request Pull request is in clean status", code: "github_merge_clean"},
		{name: "optional checks failing", action: "enable", mutation: "enablePullRequestAutoMerge", merge: true, method: "MERGE", refusal: "Pull request Pull request is in unstable status", code: "github_merge_clean"},
		{name: "different refusal", action: "enable", mutation: "enablePullRequestAutoMerge", merge: true, method: "MERGE", refusal: "Auto merge is not allowed for this repository", code: "github_merge_refused"},
		{name: "partial result cannot trigger fallback", action: "enable", mutation: "enablePullRequestAutoMerge", merge: true, method: "MERGE", refusal: "Pull request is in clean status", code: "provider_invalid_response", partial: true},
		{name: "no allowed method", action: "merge", code: "github_merge_no_method"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pair := metadataPairFixture()["data"].(map[string]any)["repository"].(map[string]any)
			pull := pair["p0"].(map[string]any)
			pull["id"] = "PR_synthetic7"
			var writes atomic.Int64
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var req struct {
					Query     string         `json:"query"`
					Variables map[string]any `json:"variables"`
				}
				if r.Method != http.MethodPost || r.URL.Path != "/graphql" || r.Header.Get("Authorization") != "Bearer test-token" || json.NewDecoder(r.Body).Decode(&req) != nil {
					t.Error("request escaped the scoped GraphQL adapter")
					w.WriteHeader(400)
					return
				}
				if strings.HasPrefix(req.Query, "query") {
					_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"repository": map[string]any{
						"mergeCommitAllowed": tc.merge, "squashMergeAllowed": tc.squash, "rebaseMergeAllowed": tc.rebase, "pullRequest": pull,
					}}})
					return
				}
				writes.Add(1)
				input, _ := req.Variables["input"].(map[string]any)
				if !strings.Contains(req.Query, "result:"+tc.mutation+"(") || input["pullRequestId"] != "PR_synthetic7" || input["clientMutationId"] != "explicit-key" {
					t.Errorf("wrong mutation: %s %v", req.Query, input)
				}
				if tc.action == "disable" {
					if input["expectedHeadOid"] != nil || input["mergeMethod"] != nil {
						t.Errorf("unexpected disarm fields: %v", input)
					}
				} else if input["expectedHeadOid"] != candidateHead || input["mergeMethod"] != tc.method {
					t.Errorf("merge target or method lost: %v", input)
				}
				result := map[string]any{"pullRequest": pull}
				resp := map[string]any{"data": map[string]any{"result": result}}
				if tc.refusal != "" {
					if !tc.partial {
						resp["data"] = map[string]any{"result": nil}
					}
					resp["errors"] = []map[string]string{{"type": "UNPROCESSABLE", "message": tc.refusal}}
				}
				_ = json.NewEncoder(w).Encode(resp)
			}))
			defer srv.Close()
			client := testGitHub(srv, "test-token")
			target, err := client.ReadPullMergeTarget(t.Context(), "owner/repo", 20, 7)
			if err != nil || target.Pull.Number != 7 || target.Pull.HeadSHA != candidateHead {
				t.Fatalf("target=%+v err=%v", target, err)
			}
			_, err = client.ChangePullMerge(t.Context(), target, tc.action, "explicit-key")
			var providerErr *Error
			if tc.code == "" && err != nil || tc.code != "" && (!errors.As(err, &providerErr) || providerErr.Code != tc.code || providerErr.OutcomeUnknown != tc.partial) {
				t.Fatalf("action error=%+v, want code %q", err, tc.code)
			}
			if tc.code == "github_merge_refused" && !strings.HasSuffix(providerErr.Message, ": "+tc.refusal) {
				t.Fatalf("refusal lost GitHub's reason: %q", providerErr.Message)
			}
			wantWrites := int64(1)
			if tc.mutation == "" {
				wantWrites = 0
			}
			if writes.Load() != wantWrites {
				t.Fatalf("writes=%d, want %d", writes.Load(), wantWrites)
			}
		})
	}
}
