package mcpadapter_test

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"sort"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/FireController-FireDevOps/FireController/internal/cli"
	"github.com/FireController-FireDevOps/FireController/internal/client"
	"github.com/FireController-FireDevOps/FireController/internal/profile"
)

func TestProjectMapEditorialAndSummaryCLIAndSDKReadOnly(t *testing.T) {
	f := mapSDKFixture(t)
	base := "/api/v1/projects/" + f.project
	var reads, writes atomic.Int64
	var observe atomic.Bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if observe.Load() && strings.HasPrefix(r.URL.Path, base+"/") {
			reads.Add(1)
			if r.Method != "GET" {
				writes.Add(1)
			}
			if r.Header.Get("X-FC-Worker") != f.sender || r.Header.Get("X-FC-Instance") != f.store.InstanceID() {
				t.Error("wrong acting worker/instance")
			}
		}
		f.handler.ServeHTTP(w, r)
	}))
	defer server.Close()
	identity := profile.Context{Profile: "chosen", ServerURL: server.URL, InstanceID: f.store.InstanceID(), ProjectID: f.project, WorkerID: f.sender}
	path := profiles(t, map[string]profile.Context{"chosen": identity}, f.credential)
	session := reviewControlsStdio(t, path, "chosen")
	var ids []string
	for i, title := range []string{"Section A", "Section B", "Archived section"} {
		var receipt client.ProjectMapReceipt
		decodeResult(t, call(t, session, "map_entry_create", map[string]any{"idempotency_key": []string{"editorial-one", "editorial-two", "editorial-archived"}[i], "entry": map[string]any{"kind": "section", "title": title, "description": "Literal \u96ea <text>", "position": 7, "archived": i == 2}}), &receipt)
		if i != 2 {
			ids = append(ids, receipt.ID)
		}
	}
	sort.Strings(ids)
	var job client.JobReceipt
	decodeResult(t, call(t, session, "jobs_create", map[string]any{"idempotency_key": "summary-job", "title": "Private title", "brief": "PRIVATE BRIEF MUST NOT LEAK"}), &job)
	observe.Store(true)
	before := mapSDKCounts(t, f)
	var empty client.JobShareableSummary
	decodeResult(t, call(t, session, "job_summary_read", map[string]any{"job_id": job.ID}), &empty)
	if empty.JobID != job.ID || empty.Revision != 0 || empty.Title != "" || empty.Body != "" || reads.Load() != 1 {
		t.Fatal(empty, reads.Load())
	}
	if after := mapSDKCounts(t, f); !reflect.DeepEqual(before, after) || writes.Load() != 0 {
		t.Fatal("empty summary read changed durable state", before, after, writes.Load())
	}
	observe.Store(false)
	apiRequest(t, f.handler, "PUT", base+"/jobs/"+job.ID+"/summary", f.admin, "summary-authored", f.sender, `{"expected_job_revision":1,"expected_revision":0,"title":"Public title","body":"Authored body"}`, 200)
	before = mapSDKCounts(t, f)
	observe.Store(true)
	var summary client.JobShareableSummary
	start := reads.Load()
	decodeResult(t, call(t, session, "job_summary_read", map[string]any{"job_id": job.ID}), &summary)
	if summary.JobID != job.ID || summary.Revision != 1 || summary.Title != "Public title" || summary.Body != "Authored body" || reads.Load() != start+1 {
		t.Fatal(summary, reads.Load()-start)
	}
	var first client.Page[client.ProjectMapEntry]
	start = reads.Load()
	decodeResult(t, call(t, session, "map_editorial_read", map[string]any{"limit": 1}), &first)
	if len(first.Items) != 1 || first.Items[0].ID != ids[0] || first.Items[0].Description != "Literal \u96ea <text>" || !first.HasMore || first.Cursor == "" || reads.Load() != start+1 {
		t.Fatal(first, reads.Load()-start)
	}
	var out, diagnostic bytes.Buffer
	start = reads.Load()
	code := cli.Run([]string{"--profiles-file", path, "--profile", "chosen", "map", "editorial", "--limit", "1", "--cursor", first.Cursor}, nil, &out, &diagnostic)
	var second client.Page[client.ProjectMapEntry]
	if code != cli.ExitSuccess || diagnostic.Len() != 0 || json.Unmarshal(out.Bytes(), &second) != nil || len(second.Items) != 1 || second.Items[0].ID != ids[1] || second.HasMore || reads.Load() != start+1 {
		t.Fatal(code, out.String(), diagnostic.String(), reads.Load()-start)
	}
	// A different route's signed cursor cannot be reused on editorial.
	var compact client.Page[client.ProjectMapSummary]
	decodeResult(t, call(t, session, "map_entry_list", map[string]any{"limit": 1}), &compact)
	if !compact.HasMore {
		t.Fatal(compact)
	}
	out.Reset()
	diagnostic.Reset()
	code = cli.Run([]string{"--profiles-file", path, "--profile", "chosen", "map", "editorial", "--cursor", compact.Cursor}, nil, &out, &diagnostic)
	if code == cli.ExitSuccess || out.Len() != 0 {
		t.Fatal("compact cursor accepted", out.String(), diagnostic.String())
	}
	start = reads.Load()
	for _, raw := range []string{`{"limit":11}`, `{"limit":null}`, `{"limit":1.5}`, `{"limit":0}`, `{"cursor":" padded"}`, `{"worker_id":"other"}`, `{"kind":"section"}`} {
		errorResult(t, call(t, session, "map_editorial_read", json.RawMessage(raw)), "invalid_arguments")
	}
	for _, raw := range []string{`{}`, `{"job_id":"../bad"}`, `{"job_id":"job","worker_id":"other"}`} {
		errorResult(t, call(t, session, "job_summary_read", json.RawMessage(raw)), "invalid_arguments")
	}
	if reads.Load() != start || writes.Load() != 0 || !reflect.DeepEqual(before, mapSDKCounts(t, f)) || f.providers.Load() != 1 {
		t.Fatal("reads changed durable state or invalid requests reached service", reads.Load()-start, writes.Load(), before, mapSDKCounts(t, f))
	}
}
