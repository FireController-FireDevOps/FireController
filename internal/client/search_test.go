package client_test

import (
	"net/http/httptest"
	"testing"

	"github.com/benhook1013/FireController/internal/client"
)

func TestJobChangesRealClient(t *testing.T) {
	f := newMutationFixture(t)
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

func TestJobChangesRejectWrongScopeAndBounds(t *testing.T) {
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
