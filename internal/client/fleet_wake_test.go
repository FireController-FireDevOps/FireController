package client_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"sync/atomic"
	"testing"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/client"
)

func TestFleetWakeReportClientSingleReadAndStrictEvidence(t *testing.T) {
	until := time.Now().UTC()
	limited := false
	sample := client.FleetWakeReport{
		ProjectID: "project-one", Since: until.Add(-time.Hour).Format(time.RFC3339Nano), Until: until.Format(time.RFC3339Nano),
		Items:   []client.FleetWakeReportItem{{WorkerID: "worker-one", WorkerName: "Worker", Cause: "job.ready", RelatedKind: "job", RelatedID: "job-one", SampleResourceID: "job-one", Count: 2, FirstAt: until.Add(-time.Minute).Format(time.RFC3339Nano), LastAt: until.Format(time.RFC3339Nano), Configured: true, Kind: "codex", Host: "host", Target: "chat", Flags: []string{"job_parked"}}},
		Omitted: 3, EventsScanned: 5, ScanLimited: &limited, Coverage: []string{"Retained source only. Delivery and attempt totals unavailable."},
	}
	var response any = sample
	var reads atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v1/instance" {
			handshake(w)
			return
		}
		if r.URL.Path == "/api/v1/projects/project-one" && r.Method == "GET" {
			write(w, http.StatusOK, client.ProjectSummary{ID: "project-one", Handle: "project-one", Name: "Project", RepositoryID: 1, Repository: "owner/repository"})
			return
		}
		reads.Add(1)
		if r.Method != "GET" || r.URL.Path != "/api/v1/projects/project-one/wake/report" || r.Header.Get("Idempotency-Key") != "" || r.Header.Get("X-FC-Worker") != "worker-one" || r.URL.Query().Get("hours") != "1" || r.URL.Query().Get("limit") != "2" || r.URL.Query().Get("worker_id") != "worker-one" {
			t.Error("wake report lost read-only route, query or binding")
		}
		write(w, http.StatusOK, response)
	}))
	defer server.Close()
	c := newClient(t, server)
	options := client.FleetWakeReportOptions{Hours: 1, Limit: 2, WorkerID: "worker-one"}
	got, err := c.FleetWakeReport(t.Context(), options)
	if err != nil || !reflect.DeepEqual(got, sample) || reads.Load() != 1 || got.Items[0].AttemptedCount != nil || got.Items[0].DeliveredCount != nil || got.Items[0].NextFireAt != nil {
		t.Fatal("unknown delivery facts changed", got, err, reads.Load())
	}
	branch := sample
	branch.Items = append([]client.FleetWakeReportItem(nil), sample.Items...)
	branch.Items[0].RelatedKind, branch.Items[0].RelatedID = "branch", "feature/retained-source"
	response = branch
	if _, err := c.FleetWakeReport(t.Context(), options); err != nil {
		t.Fatal("branch related work refused", err)
	}
	for _, change := range []struct {
		name  string
		apply func(*client.FleetWakeReport)
	}{
		{"project", func(v *client.FleetWakeReport) { v.ProjectID = "foreign" }},
		{"manager-unknown-scan", func(v *client.FleetWakeReport) { v.ScanLimited = nil }},
		{"worker", func(v *client.FleetWakeReport) { v.Items[0].WorkerID = "foreign" }},
		{"window", func(v *client.FleetWakeReport) { v.Since = v.Until }},
		{"negative", func(v *client.FleetWakeReport) { v.Items[0].Count = -1 }},
		{"cause", func(v *client.FleetWakeReport) { v.Items[0].Cause = "delivered" }},
		{"time", func(v *client.FleetWakeReport) { v.Items[0].LastAt = "yesterday" }},
		{"attempt", func(v *client.FleetWakeReport) { n := int64(-1); v.Items[0].AttemptedCount = &n }},
		{"unknown-is-not-zero", func(v *client.FleetWakeReport) { n := int64(0); v.Items[0].DeliveredCount = &n }},
		{"inconsistent-count", func(v *client.FleetWakeReport) { v.EventsScanned = 1 }},
		{"next-fire", func(v *client.FleetWakeReport) { s := "unknown"; v.Items[0].NextFireAt = &s }},
		{"omissions", func(v *client.FleetWakeReport) { v.Omitted = -1 }},
		{"scan", func(v *client.FleetWakeReport) { v.EventsScanned = 10001 }},
		{"coverage", func(v *client.FleetWakeReport) { v.Coverage = nil }},
		{"branch-control", func(v *client.FleetWakeReport) {
			v.Items[0].RelatedKind, v.Items[0].RelatedID = "branch", "branch\nprivate"
		}},
		{"pull-zero", func(v *client.FleetWakeReport) { v.Items[0].RelatedKind, v.Items[0].RelatedID = "pull", "0" }},
	} {
		t.Run(change.name, func(t *testing.T) {
			v := sample
			v.Items = append([]client.FleetWakeReportItem(nil), sample.Items...)
			change.apply(&v)
			response = v
			if _, err := c.FleetWakeReport(t.Context(), options); err == nil {
				t.Fatal("invalid wake evidence accepted")
			}
		})
	}
	// Project readers receive unknown private-suffix overflow, except for a
	// positively known visible location bound. Never fabricate false from null.
	reader := sample
	reader.Projection = "project_read"
	reader.Items = []client.FleetWakeReportItem{}
	reader.ScanLimited = nil
	response = reader
	if got, err := c.FleetWakeReport(t.Context(), options); err != nil || !reflect.DeepEqual(got, reader) {
		t.Fatalf("reader unknown scan limit was not retained: %+v %v", got, err)
	}
	visibleLimit := true
	reader.ScanLimited = &visibleLimit
	response = reader
	if got, err := c.FleetWakeReport(t.Context(), options); err != nil || !reflect.DeepEqual(got, reader) {
		t.Fatalf("reader known visible limit was not retained: %+v %v", got, err)
	}
	reader.ScanLimited = &limited
	response = reader
	if _, err := c.FleetWakeReport(t.Context(), options); err == nil {
		t.Fatal("reader accepted false private scan overflow assertion")
	}
	reader.ScanLimited = nil
	raw, _ := json.Marshal(reader)
	var readerFields map[string]any
	_ = json.Unmarshal(raw, &readerFields)
	delete(readerFields, "scan_limited")
	response = readerFields
	if _, err := c.FleetWakeReport(t.Context(), options); err == nil {
		t.Fatal("missing reader scan limit accepted")
	}
	readerFields["scan_limited"] = "unknown"
	response = readerFields
	if _, err := c.FleetWakeReport(t.Context(), options); err == nil {
		t.Fatal("non-boolean reader scan limit accepted")
	}
	encoded, _ := json.Marshal(sample)
	var unknown map[string]any
	_ = json.Unmarshal(encoded, &unknown)
	unknown["secret"] = "unsafe"
	response = unknown
	if _, err := c.FleetWakeReport(t.Context(), options); err == nil {
		t.Fatal("unknown response field accepted")
	}
	for _, field := range []string{"attempted_count", "delivered_count", "next_fire_at", "count", "configured"} {
		_ = json.Unmarshal(encoded, &unknown)
		delete(unknown, "secret")
		row := unknown["items"].([]any)[0].(map[string]any)
		delete(row, field)
		response = unknown
		if _, err := c.FleetWakeReport(t.Context(), options); err == nil {
			t.Fatal("missing required evidence field accepted", field)
		}
	}
	before := reads.Load()
	for _, invalid := range []client.FleetWakeReportOptions{{Hours: -1}, {Hours: 169}, {Limit: -1}, {Limit: 101}, {WorkerID: "../foreign"}} {
		if _, err := c.FleetWakeReport(t.Context(), invalid); err == nil {
			t.Fatal("invalid selector accepted", invalid)
		}
	}
	if reads.Load() != before {
		t.Fatal("invalid selectors sent a read")
	}
}
