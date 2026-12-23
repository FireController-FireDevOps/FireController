package client_test

import (
	"github.com/FireController-FireDevOps/FireController/internal/client"
	"strings"
	"testing"
)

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

}

func TestSearchRetainsUnobservedFindingTimes(t *testing.T) {
	body := `{"project_id":"project-one","query":"word","kind":"finding","counts":{"job":0,"note":0,"finding":1},"items":[{"kind":"finding","id":"review_run_aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa","finding":0,"source_finding_id":"finding-one","pull_number":1,"title":"Title","snippet":"word","field":"finding","status":"deferred","at":""}],"has_more":false}`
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

func TestSearchFindingNeedsItsSourceIdentity(t *testing.T) {
	missing := `{"project_id":"project-one","query":"word","kind":"finding","counts":{"job":0,"note":0,"finding":1},"items":[{"kind":"finding","id":"review_run_aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa","finding":0,"pull_number":1,"title":"Title","snippet":"word","field":"finding","status":"deferred","at":""}],"has_more":false}`
	stable := strings.Replace(missing, `"finding":0`, `"finding":0,"source_finding_id":"manual: /#%🔒"`, 1)
	options := client.SearchOptions{Query: "word", Kind: "finding", Limit: 1}
	c, _ := progressResponseClient(t, stable)
	got, err := c.Search(t.Context(), options)
	if err != nil || len(got.Items) != 1 || got.Items[0].SourceFindingID != "manual: /#%🔒" {
		t.Fatal(got, err)
	}
	for _, bad := range []string{missing, strings.Replace(stable, "manual: /#%🔒", strings.Repeat("x", 257), 1)} {
		c, _ := progressResponseClient(t, bad)
		if _, err := c.Search(t.Context(), options); err == nil {
			t.Fatal("accepted a finding without a valid source identity")
		}
	}
}

func TestJobChangesPreservesDateCertainty(t *testing.T) {
	body := `{"project_id":"project-one","days":14,"items":[{"job_id":"job-one","title":"Title","body":"Body","at":"2026-01-01T00:00:00Z","at_is_latest_possible_start":true}]}`
	c, _ := progressResponseClient(t, body)
	got, err := c.JobChanges(t.Context(), 0)
	if err != nil || len(got.Items) != 1 || !got.Items[0].AtIsLatestPossibleStart {
		t.Fatal(got, err)
	}
	c, _ = progressResponseClient(t, strings.Replace(body, `"at_is_latest_possible_start":true`, `"at_is_latest_possible_start":"true"`, 1))
	if _, err = c.JobChanges(t.Context(), 0); err == nil {
		t.Fatal("invalid certainty flag accepted")
	}
}
