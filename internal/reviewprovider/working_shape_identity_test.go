package reviewprovider

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

func TestWorkingShapeBindsRepositoryIdentityBeforeFollowingName(t *testing.T) {
	for _, tc := range []struct {
		name, identity string
		valid          bool
	}{
		{"matching", `"id":7,`, true},
		{"mismatched", `"id":8,`, false},
		{"missing", "", false},
		{"zero", `"id":0,`, false},
		{"negative", `"id":-1,`, false},
		{"null", `"id":null,`, false},
		{"wrong_type", `"id":"7",`, false},
		{"alias", `"ID":7,`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Keep WorkingShape's existing git-ref contract, which permits
			// a valid hierarchical branch longer than Repository's display cap.
			branch := strings.Repeat("part/", 60) + "main"
			var lookups, follows atomic.Int32
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				switch r.URL.Path {
				case "/repositories/7":
					lookups.Add(1)
					fmt.Fprintf(w, `{%s"full_name":"owner/one","default_branch":%q}`, tc.identity, branch)
				case "/repos/owner/one/branches/develop", "/repos/owner/one/branches/dev", "/repos/owner/one/branches/development":
					follows.Add(1)
					w.WriteHeader(http.StatusNotFound)
				case "/repos/owner/one/pulls":
					follows.Add(1)
					_, _ = w.Write([]byte("[]"))
				default:
					t.Errorf("unexpected request %s", r.URL.Path)
					w.WriteHeader(http.StatusNotFound)
				}
			}))
			defer upstream.Close()
			got, err := testGitHub(upstream, "token").ReadWorkingShape(t.Context(), 7)
			if tc.valid {
				if err != nil || got != (WorkingShape{MainBranch: branch, AllPulls: true}) || lookups.Load() != 1 || follows.Load() != 4 {
					t.Fatalf("valid identity/branch declined: %+v, %v; lookups=%d follows=%d", got, err, lookups.Load(), follows.Load())
				}
				return
			}
			var failure *Error
			if got != (WorkingShape{}) || !errors.As(err, &failure) || failure.Code != "provider_invalid_response" ||
				failure.Status != http.StatusOK || lookups.Load() != 1 || follows.Load() != 0 {
				t.Fatalf("unbound repository followed: %+v, %v; lookups=%d follows=%d", got, err, lookups.Load(), follows.Load())
			}
		})
	}
}
