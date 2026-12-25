package client_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/client"
	"github.com/FireController-FireDevOps/FireController/internal/reviews"
	"github.com/FireController-FireDevOps/FireController/internal/search"
)

func TestSearchAndJobChangesRealClient(t *testing.T) {
	f := newMutationFixture(t, reviews.EnsureSchema)
	index := search.New(f.store, filepath.Dir(f.tokenFile))
	index.Register(f.handler.(*http.ServeMux))
	server := httptest.NewServer(f.handler)
	defer server.Close()
	c := f.newClient(t, f.admin, f.sender, server.URL)
	job, err := c.CreateJob(t.Context(), "search-job", client.CreateJobRequest{Title: "Search wombat", Brief: "Private instructions"})
	if err != nil {
		t.Fatal(err)
	}
	title, body := "What changed", "Exact authored body"
	zero, one := int64(0), int64(1)
	patch := client.UpdateJobRequest{ExpectedRevision: 1, WhatChanged: &client.WhatChanged{Title: &title, Body: &body, ExpectedRevision: &zero}}
	first, err := c.UpdateJob(t.Context(), "publish-note", job.ID, patch)
	if err != nil || first.Revision != 2 {
		t.Fatal(first, err)
	}
	replay, err := c.UpdateJob(t.Context(), "publish-note", job.ID, patch)
	if err != nil || first != replay {
		t.Fatal(replay, err)
	}
	changes, err := c.JobChanges(t.Context(), 0)
	if err != nil || len(changes.Items) != 1 || changes.Items[0].Body != body || changes.Days != 14 {
		t.Fatal(changes, err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := index.Run(ctx)
	defer func() { cancel(); <-done }()
	deadline := time.Now().Add(10 * time.Second)
	for {
		got, e := c.Search(ctx, client.SearchOptions{Query: "wombat", Kind: "job", Limit: 1})
		if e == nil && len(got.Items) == 1 && got.Items[0].ID == job.ID {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal(got, e)
		}
		time.Sleep(30 * time.Millisecond)
	}
	empty := ""
	_, err = c.UpdateJob(t.Context(), "clear-note", job.ID, client.UpdateJobRequest{ExpectedRevision: 2, WhatChanged: &client.WhatChanged{Title: &empty, Body: &empty, ExpectedRevision: &one}})
	if err != nil {
		t.Fatal(err)
	}
	changes, err = c.JobChanges(t.Context(), 1)
	if err != nil || len(changes.Items) != 0 {
		t.Fatal(changes, err)
	}
	if f.providerCalls.Load() != 1 {
		t.Fatal("unexpected provider operation")
	}
}

func TestSearchAndJobChangesRejectWrongScopeAndBounds(t *testing.T) {
	good := `{"project_id":"project-one","query":"word","kind":"job","counts":{"job":1,"note":0,"finding":0},"items":[{"kind":"job","id":"job-one","title":"Title","snippet":"word","field":"brief","status":"active","at":"2026-01-01T00:00:00Z"}],"has_more":false}`
	for _, body := range []string{strings.Replace(good, "project-one", "other-project", 1), strings.Replace(good, `"job":1`, `"job":-1`, 1), strings.Replace(good, "job-one", "../bad", 1), strings.Replace(good, "2026-01-01T00:00:00Z", "bad-time", 1), strings.Replace(good, `"has_more":false`, `"has_more":true`, 1)} {
		c, _ := progressResponseClient(t, body)
		if _, err := c.Search(t.Context(), client.SearchOptions{Query: "word", Kind: "job", Limit: 1}); err == nil {
			t.Fatal("accepted invalid search shape")
		}
	}
	c, _ := progressResponseClient(t, good)
	if _, err := c.Search(t.Context(), client.SearchOptions{Query: "word", Kind: "job", Limit: 1}); err != nil {
		t.Fatal(err)
	}
	for _, body := range []string{`{"project_id":"project-one","days":31,"items":[]}`, `{"project_id":"project-one","days":14,"items":null}`, `{"project_id":"other","days":14,"items":[]}`, `{"project_id":"project-one","days":14,"items":[{"job_id":"job-one","title":"","body":"","at":"2026-01-01T00:00:00Z"}]}`} {
		c, _ := progressResponseClient(t, body)
		if _, err := c.JobChanges(t.Context(), 0); err == nil {
			t.Fatal("accepted invalid changes shape")
		}
	}
	for _, body := range []string{`{"expected_revision":1,"what_changed":null}`, `{"expected_revision":1,"what_changed":{"title":""}}`, `{"expected_revision":1,"what_changed":{"title":null,"body":""}}`, `{"expected_revision":1,"what_changed":{"title":"title","body":"body","expected_revision":null}}`, `{"expected_revision":1,"what_changed":{"title":"title","body":"body","expected_revision":-1}}`, `{"expected_revision":1,"what_changed":{"title":"title","body":"body","expected_revision":9223372036854775807}}`} {
		if _, err := client.DecodeJobPatch([]byte(body)); err == nil {
			t.Fatal("accepted incomplete what_changed")
		}
	}
}

func TestSearchRetainsUnobservedFindingTimes(t *testing.T) {
	body := `{"project_id":"project-one","query":"word","kind":"finding","counts":{"job":0,"note":0,"finding":1},"items":[{"kind":"finding","id":"review_run_aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa","finding":0,"source_finding_id":"original-first","pull_number":1,"title":"Title","snippet":"word","field":"finding","status":"deferred","at":""}],"has_more":false}`
	c, _ := progressResponseClient(t, body)
	got, err := c.Search(t.Context(), client.SearchOptions{Query: "word", Kind: "finding", Limit: 1})
	if err != nil || len(got.Items) != 1 || got.Items[0].At != "" {
		t.Fatal(got, err)
	}
	for _, bad := range []string{strings.Replace(body, "review_run_aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", "wrong-run", 1), strings.Replace(body, `"pull_number":1`, `"pull_number":0`, 1), strings.Replace(body, `"at":""`, `"at":"invalid"`, 1)} {
		c, _ := progressResponseClient(t, bad)
		if _, err := c.Search(t.Context(), client.SearchOptions{Query: "word", Kind: "finding", Limit: 1}); err == nil {
			t.Fatal("accepted malformed finding")
		}
	}
}

func TestSearchRefusalsHaveDistinctSafeAdvice(t *testing.T) {
	for _, tc := range []struct {
		code   string
		status int
		action string
	}{
		{"search_too_broad", http.StatusBadRequest, "Narrow the query or reduce the page size"},
		{"search_unavailable", http.StatusServiceUnavailable, "Try the search again in a minute"},
		{"search_cursor_changed", http.StatusConflict, "Restart the search from the first page"},
	} {
		t.Run(tc.code, func(t *testing.T) {
			s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/api/v1/instance" {
					handshake(w)
					return
				}
				write(w, tc.status, map[string]any{"error": map[string]any{"code": tc.code, "message": "private upstream location", "details": map[string]any{"untrusted": "private upstream location"}}, "request_id": "request-search"})
			}))
			defer s.Close()
			c, err := client.New(t.Context(), binding(t, s.URL))
			if err != nil {
				t.Fatal(err)
			}
			_, err = c.Search(t.Context(), client.SearchOptions{Query: "word", Kind: "job"})
			var failure *client.Error
			if !errors.As(err, &failure) || failure.Code != tc.code || failure.Status != tc.status || !strings.Contains(failure.Action, tc.action) || failure.Details != nil || strings.Contains(failure.Message, "private upstream location") {
				t.Fatalf("wrong safe advice: %#v (%v)", failure, err)
			}
		})
	}
}
