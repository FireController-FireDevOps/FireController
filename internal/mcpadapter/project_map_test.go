package mcpadapter_test

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/cli"
	"github.com/FireController-FireDevOps/FireController/internal/client"
	"github.com/FireController-FireDevOps/FireController/internal/profile"
	"github.com/FireController-FireDevOps/FireController/internal/projectmap"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func mapSDKFixture(t *testing.T) *mutationAPI {
	t.Helper()
	f := mutationFixture(t)
	if err := projectmap.EnsureSchema(t.Context(), f.store); err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	mux.Handle("/", f.handler)
	projectmap.Register(mux, f.store, nil)
	f.handler = mux
	return f
}
func mapSDKCounts(t *testing.T, f *mutationAPI) []int {
	t.Helper()
	var counts []int
	for _, table := range []string{"events", "receipts"} {
		var n int
		if err := f.store.DB().QueryRow("SELECT count(*) FROM " + table).Scan(&n); err != nil {
			t.Fatal(err)
		}
		counts = append(counts, n)
	}
	return counts
}
func TestProjectMapUnknownMCPCommitRecoversThroughCLI(t *testing.T) {
	f := mapSDKFixture(t)
	const key = "sdk-map-cross-adapter"
	var writes atomic.Int64
	committed := make(chan client.ProjectMapReceipt, 1)
	service := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/api/v1/projects/"+f.project+"/map/entries" {
			f.handler.ServeHTTP(w, r)
			return
		}
		if r.Header.Get("Idempotency-Key") != key || r.Header.Get("X-FC-Instance") != f.store.InstanceID() ||
			r.Header.Get("X-FC-Worker") != f.sender {
			t.Error("fixture map write lost its key or binding")
		}
		if writes.Add(1) != 1 {
			f.handler.ServeHTTP(w, r)
			return
		}
		record := httptest.NewRecorder()
		f.handler.ServeHTTP(record, r)
		var receipt client.ProjectMapReceipt
		if record.Code != http.StatusCreated || json.Unmarshal(record.Body.Bytes(), &receipt) != nil || receipt.ID == "" {
			t.Errorf("fixture map write did not commit: HTTP %d", record.Code)
		}
		committed <- receipt
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(record.Code)
		_, _ = w.Write([]byte("{"))
	}))
	defer service.Close()

	identity := profile.Context{Profile: "chosen", ServerURL: service.URL, InstanceID: f.store.InstanceID(), ProjectID: f.project, WorkerID: f.sender}
	profileFile := profiles(t, map[string]profile.Context{"chosen": identity}, f.credential)
	session := connect(t, adapter(t, profileFile, "chosen"), "")
	entry := map[string]any{
		"kind": "workstream", "title": "  Ordinary area  ", "description": "Ordinary local fixture",
		"phases": []any{map[string]any{"id": "first", "name": "  First phase  "}},
	}
	request := map[string]any{"idempotency_key": key, "entry": entry}
	diagnostic := diagnosticResult(t, call(t, session, "map_entry_create", request), "invalid_response", true)
	if !strings.Contains(diagnostic.Action, "same idempotency key") || writes.Load() != 1 {
		t.Fatal("unknown outcome lost explicit same-key recovery or was retried", diagnostic, writes.Load())
	}
	var original client.ProjectMapReceipt
	select {
	case original = <-committed:
	default:
		t.Fatal("no committed fixture receipt")
	}
	if original.ID == "" {
		t.Fatal("fixture did not retain a usable receipt")
	}

	// Compare the entire relevant record and journal rows, not just their counts.
	snapshot := func() []string {
		t.Helper()
		var records []string
		for _, q := range []struct {
			query string
			args  []any
		}{
			{`SELECT json_array(instance_id,principal_id,project_id,operation,target,key,fingerprint,response_json,created_at) FROM receipts WHERE project_id=? AND key=?`, []any{f.project, key}},
			{`SELECT json_array(sequence,project_id,event_type,resource_id,revision,actor_id,payload_json,created_at) FROM events WHERE project_id=? AND event_type='map.entry_created' AND resource_id=?`, []any{f.project, original.ID}},
			{`SELECT json_array(project_id,id,kind,title,state,archived,revision,state_json) FROM project_map_entries WHERE project_id=? AND id=?`, []any{f.project, original.ID}},
			{`SELECT json_array(project_id,entry_id,revision,actor_id,state_json,created_at) FROM project_map_entry_history WHERE project_id=? AND entry_id=? AND revision=1`, []any{f.project, original.ID}},
		} {
			var row string
			if err := f.store.DB().QueryRowContext(t.Context(), q.query, q.args...).Scan(&row); err != nil {
				t.Fatal(err)
			}
			records = append(records, row)
		}
		return records
	}
	countsBefore, recordsBefore := mapSDKCounts(t, f), snapshot()
	file := filepath.Join(t.TempDir(), "entry.json")
	data, err := json.Marshal(entry)
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(file, data, 0600); err != nil {
		t.Fatal(err)
	}
	var stdout, stderr bytes.Buffer
	code := cli.RunContext(t.Context(), []string{"--profiles-file", profileFile, "--profile", "chosen", "map", "create", "--file", file, "--key", key}, nil, &stdout, &stderr)
	var recovered client.ProjectMapReceipt
	if code != 0 || stderr.Len() != 0 || json.Unmarshal(stdout.Bytes(), &recovered) != nil ||
		!reflect.DeepEqual(original, recovered) || writes.Load() != 2 {
		t.Fatal("CLI did not recover the original receipt", code, stdout.String(), stderr.String(), writes.Load())
	}
	if !reflect.DeepEqual(mapSDKCounts(t, f), countsBefore) || !reflect.DeepEqual(snapshot(), recordsBefore) {
		t.Fatal("cross-adapter recovery changed the committed fixture ledger")
	}
}

func TestProjectMapToolsInvalidBeforeCredentialOrHTTP(t *testing.T) {
	var hits atomic.Int64
	service := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { hits.Add(1) }))
	defer service.Close()
	identity := localContext()
	identity.ServerURL = service.URL
	session := connect(t, adapter(t, profiles(t, map[string]profile.Context{"chosen": identity}, "missing-private-token"), "chosen"), "")
	for _, test := range []struct{ name, raw string }{
		{"map_entry_create", `{"idempotency_key":"k","entry":null}`}, {"map_entry_create", `{"idempotency_key":"k","entry":{"kind":"workstream","title":"x","Title":"alias"}}`}, {"map_entry_create", `{"idempotency_key":"k","entry":{"kind":"workstream","title":"x","archived":null}}`}, {"map_entry_create", `{"idempotency_key":"k","entry":{"kind":"workstream","title":"x","phases":[{"id":"p","name":"n","state":null}]}}`}, {"map_entry_create", `{"idempotency_key":"k","entry":{"kind":"workstream","title":"\ud800"}}`}, {"map_entry_create", `{"idempotency_key":"k","entry":{"kind":"workstream","title":"x","links":[{"label":"x","url":"javascript:bad"}]}}`}, {"map_entry_create", `{"idempotency_key":"k","entry":{"kind":"workstream","title":"x","title":"y"}}`},
		{"map_entry_replace", `{"idempotency_key":"k","entry_id":"id","expected_revision":0,"entry":{"kind":"workstream","title":"x"}}`}, {"map_entry_replace", `{"idempotency_key":"k","entry_id":"id","expected_revision":9223372036854775807,"entry":{"kind":"workstream","title":"x"}}`},
		{"map_entry_list", `{"limit":0}`}, {"map_entry_list", `{"kind":"phase"}`}, {"map_entry_list", `{"archived":"false"}`}, {"map_entry_list", `{"archived":null}`}, {"map_entry_list", `{"cursor":" padded"}`}, {"map_entry_read", `{"entry_id":"../foreign"}`}, {"map_entry_history", `{"entry_id":"id","worker_id":"other"}`}, {"map_entry_revision_read", `{"entry_id":"id","revision":0}`},
		{"job_workstream_read", `{"job_id":"id","project_id":"other"}`}, {"job_workstream_replace", `{"job_id":"id","idempotency_key":"k","expected_revision":0}`}, {"job_workstream_replace", `{"job_id":"id","idempotency_key":"k","expected_revision":null,"workstream_id":""}`}, {"job_workstream_replace", `{"job_id":"id","idempotency_key":"k","expected_revision":9223372036854775807,"workstream_id":""}`}, {"job_workstream_replace", `{"job_id":"id","idempotency_key":"k","expected_revision":0,"workstream_id":null}`}, {"job_workstream_history", `{"job_id":"id","cursor":""}`},
	} {
		diagnosticResult(t, call(t, session, test.name, json.RawMessage(test.raw)), "invalid_arguments", false)
	}
	if hits.Load() != 0 {
		t.Fatal("invalid map tool used credentials/network", hits.Load())
	}
}
func TestProjectMapToolsCancellationDoesNotWriteOrBlockReuse(t *testing.T) {
	f := mapSDKFixture(t)
	entered := make(chan struct{})
	var block atomic.Bool
	service := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if block.Load() && strings.HasSuffix(r.URL.Path, "/map/entries") {
			close(entered)
			<-r.Context().Done()
			return
		}
		f.handler.ServeHTTP(w, r)
	}))
	defer service.Close()
	session := connect(t, f.adapter(t, service.URL, f.sender), "")
	before := mapSDKCounts(t, f)
	block.Store(true)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan struct{})
	var err error
	go func() {
		_, err = session.CallTool(ctx, &mcp.CallToolParams{Name: "map_entry_list", Arguments: map[string]any{}})
		close(done)
	}()
	select {
	case <-entered:
	case <-time.After(time.Second):
		t.Fatal("map SDK read did not start")
	}
	cancel()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("SDK cancellation blocked")
	}
	if err == nil || !reflect.DeepEqual(before, mapSDKCounts(t, f)) {
		t.Fatal("cancelled read returned success or changed ledger", err)
	}
	block.Store(false)
	var page client.Page[client.ProjectMapSummary]
	decodeResult(t, call(t, session, "map_entry_list", map[string]any{}), &page)
	if page.Items == nil || len(page.Items) != 0 || !reflect.DeepEqual(before, mapSDKCounts(t, f)) {
		t.Fatal("SDK reuse changed state", page)
	}
}

func TestProjectMapToolsSectionPositionAndDiscovery(t *testing.T) {
	f := mapSDKFixture(t)
	service := httptest.NewServer(f.handler)
	defer service.Close()
	identity := profile.Context{Profile: "chosen", ServerURL: service.URL, InstanceID: f.store.InstanceID(), ProjectID: f.project, WorkerID: f.sender}
	session := connect(t, adapter(t, profiles(t, map[string]profile.Context{"chosen": identity}, f.credential), "chosen"), "")
	entry := map[string]any{"kind": "section", "title": "Narrative", "description": "# Markdown <literal>", "position": 42}
	var receipt client.ProjectMapReceipt
	decodeResult(t, call(t, session, "map_entry_create", map[string]any{"idempotency_key": "section-sdk", "entry": entry}), &receipt)
	var current client.ProjectMapEntry
	decodeResult(t, call(t, session, "map_entry_read", map[string]any{"entry_id": receipt.ID}), &current)
	if current.Kind != "section" || current.Position != 42 || current.Description != entry["description"] {
		t.Fatal(current)
	}
	var page client.Page[client.ProjectMapSummary]
	decodeResult(t, call(t, session, "map_entry_list", map[string]any{"kind": "section"}), &page)
	if len(page.Items) != 1 || page.Items[0].ID != receipt.ID {
		t.Fatal(page)
	}
	tools, err := allDiscoveredTools(t, session)
	if err != nil {
		t.Fatal(err)
	}
	var found int
	for _, tool := range tools.Tools {
		if tool.Name == "map_entry_create" || tool.Name == "map_entry_replace" || tool.Name == "map_entry_list" {
			raw, _ := json.Marshal(tool.InputSchema)
			if !strings.Contains(string(raw), `"section"`) {
				t.Fatal("section missing from schema", tool.Name)
			}
			if tool.Name != "map_entry_list" && !strings.Contains(string(raw), `"position"`) {
				t.Fatal("position missing from schema", tool.Name)
			}
			found++
		}
	}
	if found != 3 {
		t.Fatal(found)
	}
	before := mapSDKCounts(t, f)
	for _, raw := range []string{`{"idempotency_key":"bad","entry":{"kind":"section","title":"x","position":null}}`, `{"idempotency_key":"bad","entry":{"kind":"section","title":"x","position":1000001}}`, `{"idempotency_key":"bad","entry":{"kind":"section","title":"x","trigger":"wrong"}}`} {
		diagnosticResult(t, call(t, session, "map_entry_create", json.RawMessage(raw)), "invalid_arguments", false)
	}
	if !reflect.DeepEqual(before, mapSDKCounts(t, f)) {
		t.Fatal("invalid tool invocation mutated state")
	}
}
