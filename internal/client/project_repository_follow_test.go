package client_test

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/FireController-FireDevOps/FireController/internal/client"
)

func TestRepositoryFollowReceiptIdentityAndUncertainOutcome(t *testing.T) {
	for _, tc := range []struct {
		name, id, previous, outcome, lookupID, lookupHandle string
		lookupStatus, lookups                               int
		connector, valid                                    bool
	}{
		{"exact", "project-one", "old/repo", "updated", "", "", 0, 0, false, true},
		{"handle", "canonical-id", "old/repo", "updated", "canonical-id", "project-one", 200, 1, false, true},
		{"lookup failed", "canonical-id", "old/repo", "updated", "", "", 503, 1, false, false},
		{"foreign", "canonical-id", "old/repo", "updated", "foreign", "project-one", 200, 1, false, false},
		{"foreign handle", "canonical-id", "old/repo", "updated", "canonical-id", "foreign", 200, 1, false, false},
		{"connector", "canonical-id", "old/repo", "updated", "", "", 0, 0, true, false},
		{"invalid previous", "project-one", "bad", "updated", "", "", 0, 0, false, false},
		{"false unchanged", "project-one", "old/repo", "unchanged", "", "", 0, 0, false, false},
		{"false updated", "project-one", "new/repo", "updated", "", "", 0, 0, false, false},
		{"unchanged", "project-one", "new/repo", "unchanged", "", "", 0, 0, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var lookups, mutations atomic.Int64
			service := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/api/v1/instance":
					handshake(w)
				case "/api/v1/projects/project-one/repository":
					mutations.Add(1)
					if r.Method != http.MethodPost {
						t.Error("repository follow must mutate once")
					}
					write(w, 200, client.ProjectRepositoryReceipt{ID: tc.id, Outcome: tc.outcome, Repository: "new/repo", PreviousRepository: tc.previous})
				case "/api/v1/projects/project-one":
					lookups.Add(1)
					if r.Method != http.MethodGet {
						t.Error("receipt identity lookup must be read only")
					}
					if tc.lookupStatus != 200 {
						w.WriteHeader(tc.lookupStatus)
						return
					}
					write(w, 200, client.ProjectSummary{ID: tc.lookupID, Handle: tc.lookupHandle})
				default:
					t.Errorf("unexpected request %s", r.URL.Path)
					w.WriteHeader(404)
				}
			}))
			defer service.Close()
			var c *client.Client
			var err error
			if tc.connector {
				c, err = client.NewConnector(t.Context(), binding(t, service.URL).Context, service.URL, testToken, strings.Repeat("a", 64), nil)
			} else {
				c, err = client.New(t.Context(), binding(t, service.URL))
			}
			if err != nil {
				t.Fatal(err)
			}
			defer c.Close()
			receipt, err := c.FollowProjectRepository(t.Context(), "retained-key", "new/repo")
			if tc.valid {
				if err != nil || receipt.ID != tc.id {
					t.Fatalf("valid receipt refused: %+v %v", receipt, err)
				}
			} else {
				var failure *client.Error
				if !errors.As(err, &failure) || failure.Code != "invalid_response" || !failure.OutcomeUnknown || receipt != (client.ProjectRepositoryReceipt{}) {
					t.Fatalf("lost uncertain mutation outcome: %+v %v", receipt, err)
				}
			}
			if mutations.Load() != 1 || lookups.Load() != int64(tc.lookups) {
				t.Fatal("unexpected request count", mutations.Load(), lookups.Load())
			}
		})
	}
}

func TestRepositoryFollowRejectsDotSegmentNamesBeforeAndAfterMutation(t *testing.T) {
	receipt := client.ProjectRepositoryReceipt{ID: "project-one", Repository: "new/repo", PreviousRepository: "old/repo", Outcome: "updated"}
	var writes atomic.Int64
	service := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/instance":
			handshake(w)
		case "/api/v1/projects/project-one/repository":
			writes.Add(1)
			write(w, 200, receipt)
		default:
			t.Errorf("unexpected request %s", r.URL.Path)
			w.WriteHeader(404)
		}
	}))
	defer service.Close()
	c := newClient(t, service)
	for _, name := range []string{"owner/.", "owner/.."} {
		if client.ValidateCreateProject(client.CreateProjectRequest{Name: "Project", Repository: name}) == nil {
			t.Fatal("dot-segment project registration accepted", name)
		}
		if client.ValidateRepositoryName(name) == nil {
			t.Fatal("dot-segment selector accepted", name)
		}
		before := writes.Load()
		if _, err := c.FollowProjectRepository(t.Context(), "retained-key", name); err == nil || writes.Load() != before {
			t.Fatal("dot-segment selector mutated", name)
		}

		for _, previous := range []bool{false, true} {
			receipt.Repository, receipt.PreviousRepository = "new/repo", "old/repo"
			if previous {
				receipt.PreviousRepository = name
			} else {
				receipt.Repository = name
			}
			got, err := c.FollowProjectRepository(t.Context(), "retained-key", "new/repo")
			var failure *client.Error
			if !errors.As(err, &failure) || failure.Code != "invalid_response" || !failure.OutcomeUnknown || got != (client.ProjectRepositoryReceipt{}) {
				t.Fatalf("invalid receipt lost uncertain outcome: %+v %v", got, err)
			}
		}
	}
	for _, name := range []string{"owner/.github", "owner/repo..", "owner/a.b", "owner/repo-name"} {
		if err := client.ValidateRepositoryName(name); err != nil {
			t.Fatalf("ordinary valid repository name %q refused: %v", name, err)
		}
	}
}
