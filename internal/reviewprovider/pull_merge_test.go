package reviewprovider

import (
	"cmp"
	"context"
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
		errorType                                     string // UNPROCESSABLE unless given; "none" leaves it out.
		merge, squash, rebase, partial, unknown       bool
		ghost                                         bool
	}{
		{name: "arm prefers merge", action: "enable", mutation: "enablePullRequestAutoMerge", method: "MERGE", merge: true, squash: true, rebase: true},
		{name: "direct squash", action: "merge", mutation: "mergePullRequest", method: "SQUASH", squash: true, rebase: true},
		{name: "rebase only", action: "merge", mutation: "mergePullRequest", method: "REBASE", rebase: true},
		{name: "auto-merge by a deleted account", action: "disable", mutation: "disablePullRequestAutoMerge", ghost: true},
		{name: "disarm", action: "disable", mutation: "disablePullRequestAutoMerge"},
		{name: "already clean", action: "enable", mutation: "enablePullRequestAutoMerge", merge: true, method: "MERGE", refusal: "Pull request Pull request is in clean status", code: "github_merge_clean"},
		{name: "optional checks failing", action: "enable", mutation: "enablePullRequestAutoMerge", merge: true, method: "MERGE", refusal: "Pull request Pull request is in unstable status", code: "github_merge_clean"},
		{name: "different refusal", action: "enable", mutation: "enablePullRequestAutoMerge", merge: true, method: "MERGE", refusal: "Auto merge is not allowed for this repository", code: "github_merge_refused"},
		{name: "partial result cannot trigger fallback", action: "enable", mutation: "enablePullRequestAutoMerge", merge: true, method: "MERGE", refusal: "Pull request is in clean status", code: "provider_invalid_response", partial: true, unknown: true},
		{name: "merge refused", action: "merge", mutation: "mergePullRequest", merge: true, method: "MERGE", refusal: "Base branch was modified. Review and try the merge again.", code: "github_merge_refused"},
		{name: "head moved", action: "merge", mutation: "mergePullRequest", merge: true, method: "MERGE", errorType: "STALE_DATA", refusal: "Head sha didn't match expected oid", code: "github_merge_refused"},
		{name: "no permission", action: "merge", mutation: "mergePullRequest", merge: true, method: "MERGE", errorType: "FORBIDDEN", refusal: "Resource not accessible", code: "provider_unauthorized"},
		{name: "missing check under another type", action: "merge", mutation: "mergePullRequest", merge: true, method: "MERGE", errorType: "INTERNAL", refusal: `Required status check "` + MergeGateContext + `" is expected.`, code: "github_merge_refused"},
		{name: "moved branch without a type", action: "merge", mutation: "mergePullRequest", merge: true, method: "MERGE", errorType: "none", refusal: "Base branch was modified. Review and try the merge again.", code: "github_merge_refused"},
		{name: "general error can follow a merge", action: "merge", mutation: "mergePullRequest", merge: true, method: "MERGE", errorType: "none", refusal: "Something went wrong while executing your query.", code: "github_merge_refused", unknown: true},
		{name: "unfamiliar error can follow a merge", action: "merge", mutation: "mergePullRequest", merge: true, method: "MERGE", errorType: "INTERNAL", refusal: "Timeout", code: "github_merge_refused", unknown: true},
		{name: "no allowed method", action: "merge", code: "github_merge_no_method"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pair := metadataPairFixture()["data"].(map[string]any)["repository"].(map[string]any)
			pull := pair["p0"].(map[string]any)
			pull["id"] = "PR_synthetic7"
			if tc.ghost {
				pull["autoMergeRequest"] = map[string]any{"mergeMethod": "SQUASH", "enabledBy": nil, "enabledAt": "2026-12-11T08:00:00Z"}
			}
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
					refusal := map[string]string{"type": cmp.Or(tc.errorType, "UNPROCESSABLE"), "message": tc.refusal}
					if tc.errorType == "none" {
						delete(refusal, "type")
					}
					resp["errors"] = []map[string]string{refusal}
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
			if tc.code == "" && err != nil || tc.code != "" && (!errors.As(err, &providerErr) || providerErr.Code != tc.code || providerErr.OutcomeUnknown != tc.unknown) {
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

func TestPullMergeTargetReadsStayReads(t *testing.T) {
	calls := 0
	g := &GitHub{baseURL: "http://127.0.0.1:1234", httpClient: &http.Client{Transport: ciRoundTripper(func(*http.Request) (*http.Response, error) {
		calls++
		return nil, errors.New("offline")
	})}}
	held := errors.New("read held")
	g.SetReadGate(func(context.Context) error { return held })
	if _, err := g.ReadPullMergeTarget(t.Context(), "owner/repo", 20, 7); !errors.Is(err, held) || calls != 0 {
		t.Fatalf("gate error %v, calls %d", err, calls)
	}
	g.SetReadGate(nil)
	_, err := g.ReadPullMergeTarget(t.Context(), "owner/repo", 20, 7)
	var failure *Error
	if !errors.As(err, &failure) || failure.OutcomeUnknown || calls != 1 {
		t.Fatalf("transport failure %+v, calls %d", failure, calls)
	}
}

func TestPullMergeTargetChangedBeforeDispatch(t *testing.T) {
	for _, action := range []string{"merge", "enable", "disable"} {
		t.Run(action, func(t *testing.T) {
			var reads, writes atomic.Int64
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var in struct{ Query string }
				if json.NewDecoder(r.Body).Decode(&in) != nil || in.Query != pullMergeTargetQuery {
					writes.Add(1)
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				pull := metadataPairFixture()["data"].(map[string]any)["repository"].(map[string]any)["p0"].(map[string]any)
				pull["id"] = "PR_synthetic7"
				if reads.Add(1) > 1 {
					pull["baseRefName"] = "other"
				}
				_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"repository": map[string]any{
					"mergeCommitAllowed": true, "squashMergeAllowed": false, "rebaseMergeAllowed": false, "pullRequest": pull,
				}}})
			}))
			defer srv.Close()
			g := testGitHub(srv, "synthetic")
			target, err := g.ReadPullMergeTarget(t.Context(), "owner/repo", 20, 7)
			if err != nil {
				t.Fatal(err)
			}
			_, err = g.ChangePullMerge(t.Context(), target, action, "local")
			if !hasCode(err, "github_merge_target_changed") || reads.Load() != 2 || writes.Load() != 0 {
				t.Fatalf("reads=%d writes=%d err=%v", reads.Load(), writes.Load(), err)
			}
		})
	}
}
