package client_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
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
