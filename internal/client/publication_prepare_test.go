package client_test

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/FireController-FireDevOps/FireController/internal/client"
	"github.com/FireController-FireDevOps/FireController/internal/publicsitemodel"
)

func TestPublicationChangesSourceLimitDoesNotCountHTMLEscaping(t *testing.T) {
	description := strings.Repeat("<", 1500)
	raw := []byte(`{"expected_revision":1,"description":"` + description + `"}`)
	plan, err := client.DecodePublicationChanges(raw)
	if err != nil || plan.Description == nil || *plan.Description != description {
		t.Fatal("bounded source description was rejected or changed")
	}
}

func TestPublicationChangesRejectAmbiguousOrImplicitSelections(t *testing.T) {
	good := `{"expected_revision":1,"job_refs":{"upsert":[{"key":"release","job_id":"job_` + strings.Repeat("a", 32) + `","summary_revision":2}]}}`
	if _, err := client.DecodePublicationChanges([]byte(good)); err != nil {
		t.Fatal(err)
	}
	for _, raw := range []string{
		`{}`, `{"expected_revision":1}`, `{"expected_revision":0,"description":"text"}`,
		`{"expected_revision":1,"description":null}`, `{"expected_revision":1,"description":"text","enabled":true}`,
		`{"expected_revision":1,"Description":"text"}`, `{"expected_revision":1,"description":"a","description":"b"}`,
		`{"expected_revision":1,"job_refs":{}}`, `{"expected_revision":1,"job_refs":{"remove":null}}`,
		`{"expected_revision":1,"job_refs":{"remove":["missing","missing"]}}`,
		strings.Replace(good, `"summary_revision":2`, `"summary_revision":0`, 1),
		strings.Replace(good, `"summary_revision":2`, `"summary_revision":null`, 1),
		strings.Replace(good, `"summary_revision":2`, `"summary_revision":2,"latest":true`, 1),
		strings.Replace(good, `}]}}`, `}],"remove":["release"]}}`, 1),
		`{"expected_revision":1,"reviews":{"upsert":[{"number":3,"title":"Approved","url":"https://github.com/example/project/pull/4"}]}}`,
		strings.Repeat(" ", client.MaxPublicationChangesBytes) + good,
	} {
		if _, err := client.DecodePublicationChanges([]byte(raw)); err == nil {
			t.Fatal("admitted ambiguous publication edits", raw)
		}
	}
	cleared, err := client.DecodePublicationChanges([]byte(`{"expected_revision":1,"description":"","reviews":{"remove":[3]}}`))
	if err != nil || cleared.Description == nil || *cleared.Description != "" {
		t.Fatal("explicit clear lost", cleared, err)
	}
	raw, _ := json.Marshal(cleared)
	if strings.Contains(string(raw), "job_refs") {
		t.Fatal("omitted collection became edit", string(raw))
	}
}

func TestPreparePublicationNamesRetainedOnlySizeHintWithoutPreview(t *testing.T) {
	original := publicationInput(t)
	original.Manifest.Presentation.SuggestedMaxPRFiles = 25
	retained, err := publicsitemodel.NormalizeRetainedManifest(original.Manifest)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(original)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := client.DecodePublicationInput(raw); err == nil {
		t.Fatal("legacy presentation hint was admitted as new authoring input")
	}
	var reads, unexpected atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/instance":
			handshake(w)
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/projects/project-one/publication":
			reads.Add(1)
			write(w, http.StatusOK, client.PublicationConfiguration{Revision: 2, Enabled: true, Manifest: &retained})
		default:
			unexpected.Add(1)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()
	c := newClient(t, srv)
	defer c.Close()
	description := "New approved description"
	input, hash, err := c.PreparePublication(t.Context(), client.PublicationChanges{ExpectedRevision: 2, Description: &description})
	var failure *client.Error
	if !errors.As(err, &failure) || failure.Code != "publication_legacy_size_hint" || failure.Status != http.StatusConflict ||
		!strings.Contains(failure.Action, "omit presentation.suggested_max_pr_files") || failure.OutcomeUnknown {
		t.Fatalf("expected named actionable local refusal, got %v", err)
	}
	if input.ExpectedRevision != 0 || hash != "" || reads.Load() != 1 || unexpected.Load() != 0 {
		t.Fatalf("refusal returned preparation or made extra calls: revision=%d hash=%q reads=%d other=%d", input.ExpectedRevision, hash, reads.Load(), unexpected.Load())
	}
	current, err := c.Publication(t.Context())
	if err != nil || current.Manifest == nil || current.Manifest.Presentation.SuggestedMaxPRFiles != 25 || current.Manifest.Description != retained.Description {
		t.Fatalf("retained source no longer reads unchanged: %+v, %v", current, err)
	}
}
