package client_test

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/FireController-FireDevOps/FireController/internal/client"
	"github.com/FireController-FireDevOps/FireController/internal/projectmap"
)

func TestProjectMapPartialClientActualAPILostReceiptReplayAndPreservation(t *testing.T) {
	f := newMutationFixture(t)
	if err := projectmap.EnsureSchema(t.Context(), f.store); err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	mux.Handle("/", f.handler)
	projectmap.Register(mux, f.store)
	var lose atomic.Bool
	lose.Store(true)
	var reads, writes atomic.Int64
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "/map/entries/") {
			if r.Method == "GET" {
				reads.Add(1)
			}
			if r.Method == "PATCH" {
				writes.Add(1)
				if lose.CompareAndSwap(true, false) {
					recorder := httptest.NewRecorder()
					mux.ServeHTTP(recorder, r)
					if recorder.Code != 200 {
						t.Error("write did not commit", recorder.Body.String())
					}
					w.Header().Set("Content-Type", "application/json")
					w.WriteHeader(recorder.Code)
					_, _ = io.WriteString(w, "{")
					return
				}
			}
		}
		mux.ServeHTTP(w, r)
	}))
	defer s.Close()
	c := f.newClient(t, f.admin, f.sender, s.URL)
	initial := mapEditable()
	initial.Position = 42
	original, err := c.CreateProjectMapEntry(t.Context(), "create", initial)
	if err != nil {
		t.Fatal(err)
	}
	changes, err := client.DecodeProjectMapChanges([]byte(`{"title":"  Renamed  ","links":[],"description":"","position":0}`))
	if err != nil {
		t.Fatal(err)
	}
	request := client.UpdateProjectMapEntryRequest{ExpectedRevision: 1, Changes: changes}
	_, err = c.UpdateProjectMapEntry(t.Context(), "patch-once", original.ID, request)
	var failure *client.Error
	if !errors.As(err, &failure) || !failure.OutcomeUnknown || writes.Load() != 1 || reads.Load() != 0 {
		t.Fatalf("hidden read/retry or lost uncertainty %v writes=%d reads=%d", err, writes.Load(), reads.Load())
	}
	events := f.eventCount(t)
	replay, err := c.UpdateProjectMapEntry(t.Context(), "patch-once", original.ID, request)
	if err != nil || replay.Revision != 2 || replay.Outcome != "updated" || f.eventCount(t) != events || reads.Load() != 0 {
		t.Fatal(replay, err)
	}
	current, err := c.ProjectMapEntry(t.Context(), original.ID)
	if err != nil || current.Title != "Renamed" || current.Position != 0 || current.Description != "" || len(current.Links) != 0 || !reflect.DeepEqual(current.Phases, mapEditable().Phases) || current.Where != mapEditable().Where {
		t.Fatal(current, err)
	}
	_, err = c.UpdateProjectMapEntry(t.Context(), "stale", original.ID, request)
	if !errors.As(err, &failure) || failure.OutcomeUnknown || failure.Code != "revision_conflict" {
		t.Fatal(err)
	}
	request.ExpectedRevision = 2
	unchanged, err := c.UpdateProjectMapEntry(t.Context(), "noop", original.ID, request)
	if err != nil || unchanged.Revision != 2 || unchanged.Outcome != "unchanged" || f.eventCount(t) != events {
		t.Fatal(unchanged, err)
	}
	captured, err := c.ProjectMapRevision(t.Context(), original.ID, 1)
	if err != nil || captured.State.Title != mapEditable().Title || captured.State.Description == "" || len(captured.State.Links) != 1 {
		t.Fatal(captured, err)
	}
}

func TestProjectMapPartialClientStrictLocalInputAndExactBody(t *testing.T) {
	var calls atomic.Int64
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v1/instance" {
			handshake(w)
			return
		}
		calls.Add(1)
		if r.Method != "PATCH" || r.URL.Path != "/api/v1/projects/project-one/map/entries/entry-one" || r.Header.Get("Idempotency-Key") != "update" {
			t.Error("wrong mutation binding", r.Method, r.URL.Path)
		}
		var body map[string]json.RawMessage
		if json.NewDecoder(r.Body).Decode(&body) != nil || len(body) != 2 || string(body["expected_revision"]) != "2" || string(body["changes"]) != `{"state":"complete"}` {
			t.Error("unexpected body", body)
		}
		write(w, 200, client.ProjectMapReceipt{ID: "entry-one", Revision: 3, Outcome: "updated"})
	}))
	defer s.Close()
	c := newClient(t, s)
	for _, raw := range []string{`{}`, `null`, `{"kind":"workstream"}`, `{"state":null}`, `{"state":"a","state":"b"}`, `{"State":"x"}`, `{"phases":null}`, `{"links":null}`, `{"phases":[{"id":"first","name":"First","state":null}]}`, `{"title":" "}`, `{"position":-1}`, `{"links":[{"label":"x","url":"javascript:bad"}]}`} {
		if _, err := client.DecodeProjectMapChanges([]byte(raw)); err == nil {
			t.Fatal("accepted", raw)
		}
	}
	for _, rev := range []int64{0, -1} {
		state := "complete"
		_, err := c.UpdateProjectMapEntry(t.Context(), "update", "entry-one", client.UpdateProjectMapEntryRequest{ExpectedRevision: rev, Changes: client.ProjectMapChanges{State: &state}})
		if err == nil {
			t.Fatal("invalid guard admitted")
		}
	}
	if calls.Load() != 0 {
		t.Fatal("local invalid input dispatched")
	}
	changes, err := client.DecodeProjectMapChanges([]byte(`{"state":"complete"}`))
	if err != nil {
		t.Fatal(err)
	}
	if _, err = c.UpdateProjectMapEntry(t.Context(), "update", "entry-one", client.UpdateProjectMapEntryRequest{ExpectedRevision: 2, Changes: changes}); err != nil {
		t.Fatal(err)
	}
	if calls.Load() != 1 {
		t.Fatal("update expanded into extra calls")
	}
}

func TestProjectMapTypedChangesRequireUTF8BeforeEncoding(t *testing.T) {
	bad := string([]byte{0xff})
	fields := []client.ProjectMapChanges{
		{Title: &bad}, {Description: &bad}, {State: &bad}, {Where: &bad}, {Next: &bad}, {Trigger: &bad},
		{Phases: &[]client.ProjectMapPhase{{ID: bad, Name: "Valid"}}},
		{Phases: &[]client.ProjectMapPhase{{ID: "first", Name: bad}}},
		{Phases: &[]client.ProjectMapPhase{{ID: "first", Name: "Valid", State: bad}}},
		{Links: &[]client.ProjectMapLink{{Label: bad, URL: "https://example.test"}}},
		{Links: &[]client.ProjectMapLink{{Label: "Valid", URL: bad}}},
	}
	for i, changes := range fields {
		if err := client.ValidateUpdateProjectMapEntryRequest(client.UpdateProjectMapEntryRequest{ExpectedRevision: 1, Changes: changes}); err == nil {
			t.Fatalf("typed changes case %d accepted invalid UTF-8", i)
		}
	}
	valid := "R\u014dp\u016b \U0001f407 \ufffd"
	changes := client.ProjectMapChanges{State: &valid}
	if err := client.ValidateUpdateProjectMapEntryRequest(client.UpdateProjectMapEntryRequest{ExpectedRevision: 1, Changes: changes}); err != nil {
		t.Fatal(err)
	}
	encoded, err := json.Marshal(changes)
	if err != nil {
		t.Fatal(err)
	}
	decoded, err := client.DecodeProjectMapChanges(encoded)
	if err != nil || decoded.State == nil || *decoded.State != valid {
		t.Fatalf("valid Unicode not preserved: %s, %v", encoded, err)
	}
}

func TestProjectMapChangesSizeDoesNotChargePlaceholderFields(t *testing.T) {
	const capBytes = 64 << 10
	// Literal markup is valid project prose and expands under JSON encoding.
	// The two selected fields fit the wire limit, and the real entry with
	// its short retained title lands exactly on the full-record limit.
	description := strings.Repeat("<", 1615) + strings.Repeat("x", 6577)
	where := strings.Repeat("<", 8189)
	entry := client.ProjectMapEditable{Kind: "workstream", Title: "A", Description: description, Where: where, Phases: []client.ProjectMapPhase{}, Links: []client.ProjectMapLink{}}
	full, err := json.Marshal(entry)
	if err != nil || len(full) != capBytes {
		t.Fatalf("full fixture bytes=%d, err=%v", len(full), err)
	}
	if _, err := client.DecodeProjectMapEditable(full); err != nil {
		t.Fatalf("valid full record at encoding limit: %v", err)
	}
	raw, err := json.Marshal(client.ProjectMapChanges{Description: &description, Where: &where})
	if err != nil || len(raw) > capBytes {
		t.Fatalf("selected fixture bytes=%d, err=%v", len(raw), err)
	}
	changes, err := client.DecodeProjectMapChanges(raw)
	if err != nil || changes.Title != nil || changes.Description == nil || *changes.Description != description || changes.Where == nil || *changes.Where != where {
		t.Fatalf("selected fields were rejected or altered: %v", err)
	}
	if err := client.ValidateUpdateProjectMapEntryRequest(client.UpdateProjectMapEntryRequest{ExpectedRevision: 1, Changes: changes}); err != nil {
		t.Fatalf("typed selected fields were rejected: %v", err)
	}
	entry.Title = "AB"
	above, err := json.Marshal(entry)
	if err != nil || len(above) != capBytes+1 {
		t.Fatalf("oversize full record bytes=%d, err=%v", len(above), err)
	}
	if _, err := client.DecodeProjectMapEditable(above); err == nil {
		t.Fatal("full decoder accepted a record above its encoded limit")
	}
	if _, err := client.DecodeProjectMapChanges(append(raw, []byte(strings.Repeat(" ", capBytes+1-len(raw)))...)); err == nil {
		t.Fatal("selected decoder accepted input above its raw size limit")
	}
}
