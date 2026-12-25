package mcpadapter_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/FireController-FireDevOps/FireController/internal/client"
	"github.com/FireController-FireDevOps/FireController/internal/profile"
)

func TestProjectMapPartialToolSDKActualAPINoHiddenReadAndReplay(t *testing.T) {
	f := mapSDKFixture(t)
	var reads, writes atomic.Int64
	collectionPath := "/api/v1/projects/" + f.project + "/map/entries"
	service := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == collectionPath || strings.HasPrefix(r.URL.Path, collectionPath+"/") {
			if r.Method == "GET" {
				reads.Add(1)
			}
			if r.Method == "PATCH" {
				writes.Add(1)
			}
		}
		f.handler.ServeHTTP(w, r)
	}))
	defer service.Close()
	identity := profile.Context{Profile: "chosen", ServerURL: service.URL, InstanceID: f.store.InstanceID(), ProjectID: f.project, WorkerID: f.sender}
	path := profiles(t, map[string]profile.Context{"chosen": identity}, f.credential)
	session := connect(t, adapter(t, path, "chosen"), "")
	catalog, err := allDiscoveredTools(t, session)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, tool := range catalog.Tools {
		if tool.Name == "map_entry_update" {
			found = true
			a := tool.Annotations
			if a == nil || a.ReadOnlyHint || !a.IdempotentHint || a.DestructiveHint == nil || !*a.DestructiveHint || a.OpenWorldHint == nil || *a.OpenWorldHint {
				t.Fatal("wrong partial mutation effects")
			}
		}
	}
	if !found {
		t.Fatal("partial update missing from discovery")
	}
	var created client.ProjectMapReceipt
	decodeResult(t, call(t, session, "map_entry_create", map[string]any{"idempotency_key": "partial-create", "entry": map[string]any{"kind": "workstream", "title": "Area", "description": "PRIVATE_UNCHANGED", "phases": []any{map[string]any{"id": "first", "name": "First"}}}}), &created)
	request := map[string]any{"entry_id": created.ID, "expected_revision": 1, "idempotency_key": "partial-update", "changes": map[string]any{"state": "Ready"}}
	var updated client.ProjectMapReceipt
	beforeReads := reads.Load()
	decodeResult(t, call(t, session, "map_entry_update", request), &updated)
	if updated.Revision != 2 || updated.Outcome != "updated" || reads.Load() != beforeReads || writes.Load() != 1 {
		t.Fatal(updated, reads.Load(), writes.Load())
	}
	before := mapSDKCounts(t, f)
	var replay client.ProjectMapReceipt
	beforeReads = reads.Load()
	decodeResult(t, call(t, session, "map_entry_update", request), &replay)
	if replay != updated || reads.Load() != beforeReads || !reflect.DeepEqual(before, mapSDKCounts(t, f)) {
		t.Fatal("replay changed effects")
	}
	stale := map[string]any{"entry_id": created.ID, "expected_revision": 1, "idempotency_key": "stale", "changes": map[string]any{"state": "Ready"}}
	diagnosticResult(t, call(t, session, "map_entry_update", stale), "revision_conflict", false)
	beforeWrites := writes.Load()
	for i, changes := range []any{nil, map[string]any{}, map[string]any{"kind": "section"}, map[string]any{"state": nil}, map[string]any{"links": nil}} {
		bad := map[string]any{"entry_id": created.ID, "expected_revision": 2, "idempotency_key": string(rune('a' + i)), "changes": changes}
		diagnosticResult(t, call(t, session, "map_entry_update", bad), "invalid_arguments", false)
	}
	if writes.Load() != beforeWrites || !reflect.DeepEqual(before, mapSDKCounts(t, f)) {
		t.Fatal("invalid changes dispatched")
	}
	var current client.ProjectMapEntry
	beforeReads = reads.Load()
	decodeResult(t, call(t, session, "map_entry_read", map[string]any{"entry_id": created.ID}), &current)
	if reads.Load() != beforeReads+1 || current.Revision != 2 || current.Description != "PRIVATE_UNCHANGED" || len(current.Phases) != 1 || current.Phases[0].ID != "first" || current.State != "Ready" {
		t.Fatal(current)
	}
	// A selected empty string clears only that field; unselected phase state survives.
	beforeReads = reads.Load()
	decodeResult(t, call(t, session, "map_entry_update", map[string]any{"entry_id": created.ID, "expected_revision": 2, "idempotency_key": "clear", "changes": map[string]any{"description": ""}}), &updated)
	if updated.Revision != 3 || reads.Load() != beforeReads {
		t.Fatal(updated, reads.Load(), beforeReads)
	}
	var cleared client.ProjectMapRevision
	decodeResult(t, call(t, session, "map_entry_revision_read", map[string]any{"entry_id": created.ID, "revision": 3}), &cleared)
	if reads.Load() != beforeReads+1 || cleared.Revision != 3 || cleared.State.Description != "" || !reflect.DeepEqual(cleared.State.Phases, current.Phases) {
		t.Fatalf("revision 3 did not keep the explicit clear and existing phase: %+v", cleared)
	}
}

func TestProjectMapPartialToolCanonicalizesIntegralPosition(t *testing.T) {
	f := mapSDKFixture(t)
	service := httptest.NewServer(f.handler)
	defer service.Close()
	path := profiles(t, map[string]profile.Context{"chosen": {Profile: "chosen", ServerURL: service.URL, InstanceID: f.store.InstanceID(), ProjectID: f.project, WorkerID: f.sender}}, f.credential)
	session := connect(t, adapter(t, path, "chosen"), "")
	var receipt client.ProjectMapReceipt
	decodeResult(t, call(t, session, "map_entry_create", map[string]any{"idempotency_key": "position-create", "entry": map[string]any{"kind": "section", "title": "Queue"}}), &receipt)
	id := receipt.ID
	for i, raw := range []string{"1.0", "1e6"} {
		decodeResult(t, call(t, session, "map_entry_update", map[string]any{"entry_id": id, "idempotency_key": "position-" + raw, "expected_revision": i + 1, "changes": map[string]any{"position": json.Number(raw)}}), &receipt)
		if receipt.Revision != int64(i+2) || receipt.Outcome != "updated" {
			t.Fatalf("integral representation failed: %s, %+v", raw, receipt)
		}
	}
	for _, raw := range []string{"1.5", "1000001", "-1"} {
		diagnosticResult(t, call(t, session, "map_entry_update", map[string]any{"entry_id": id, "idempotency_key": "position-invalid", "expected_revision": 3, "changes": map[string]any{"position": json.Number(raw)}}), "invalid_arguments", false)
	}
	decodeResult(t, call(t, session, "map_entry_update", map[string]any{"entry_id": id, "idempotency_key": "position-omitted", "expected_revision": 3, "changes": map[string]any{"title": "Renamed"}}), &receipt)
	var current client.ProjectMapEntry
	decodeResult(t, call(t, session, "map_entry_read", map[string]any{"entry_id": id}), &current)
	if current.Revision != 4 || current.Position != 1000000 || current.Title != "Renamed" {
		t.Fatal(current)
	}
}
