package client_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/client"
	"github.com/FireController-FireDevOps/FireController/internal/core"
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
	_, claimErr := c.ClaimWakeLocation(t.Context(), "invalid-wake-target", client.WakeLocationClaim{Kind: "codex", Host: "host", Target: "-chat"})
	checkError(t, claimErr, "validation_failed")
	if reads.Load() != 0 {
		t.Fatal("invalid wake target reached service")
	}
	options := client.FleetWakeReportOptions{Hours: 1, Limit: 2, WorkerID: "worker-one"}
	got, err := c.FleetWakeReport(t.Context(), options)
	if err != nil || !reflect.DeepEqual(got, sample) || reads.Load() != 1 || got.Items[0].AttemptedCount != nil || got.Items[0].DeliveredCount != nil || got.Items[0].NextFireAt != nil {
		t.Fatal("unknown delivery facts changed", got, err, reads.Load())
	}
	// core.AppendEventAt accepts fixed nine-digit UTC event timestamps, including trailing
	// zeros that RFC3339Nano's formatter omits. Return the stored strings as-is.
	retainedTimes := sample
	retainedTimes.Items = append([]client.FleetWakeReportItem(nil), sample.Items...)
	const storedLayout = "2006-01-02T15:04:05.000000000Z"
	retainedTimes.Items[0].FirstAt = until.Add(-time.Minute).Truncate(time.Second).Format(storedLayout)
	retainedTimes.Items[0].LastAt = until.Truncate(time.Second).Format(storedLayout)
	response = retainedTimes
	if got, err := c.FleetWakeReport(t.Context(), options); err != nil || !reflect.DeepEqual(got, retainedTimes) {
		t.Fatalf("fixed-width retained events refused or rewritten: %v", err)
	}
	branch := sample
	branch.Items = append([]client.FleetWakeReportItem(nil), sample.Items...)
	branch.Items[0].RelatedKind, branch.Items[0].RelatedID = "branch", "feature/retained-source"
	response = branch
	if _, err := c.FleetWakeReport(t.Context(), options); err != nil {
		t.Fatal("branch related work refused", err)
	}
	// A historical Codex target with a leading hyphen can be read for
	// maintenance; the report itself supplies no new enrollment/delivery authority.
	retained := sample
	retained.Items = append([]client.FleetWakeReportItem(nil), sample.Items...)
	retained.Items[0].Target = "-chat"
	retained.Items = append(retained.Items, client.FleetWakeReportItem{
		WorkerID: "worker-one", WorkerName: "Worker", Cause: "wake_location",
		Source: "wake_location", Configured: true, Kind: "codex", Host: "host", Target: "-chat",
		Flags: []string{},
	})
	response = retained
	if got, err := c.FleetWakeReport(t.Context(), options); err != nil || !reflect.DeepEqual(got, retained) {
		t.Fatalf("retained attention and location evidence refused: %+v %v", got, err)
	}
	// Historical non-Codex destinations are retained evidence as well. A
	// mixed manager response must not lose otherwise valid Codex rows.
	for _, kind := range []string{"claude", "routine"} {
		t.Run("retained-"+kind, func(t *testing.T) {
			v := retained
			v.Items = append([]client.FleetWakeReportItem(nil), retained.Items...)
			v.Items[1].Kind, v.Items[1].Host, v.Items[1].Target = kind, "retained host", "retained/path"
			response = v
			if got, err := c.FleetWakeReport(t.Context(), options); err != nil || !reflect.DeepEqual(got, v) {
				t.Fatalf("retained %s report refused: %+v %v", kind, got, err)
			}
			if client.ValidateWakeLocationClaim(client.WakeLocationClaim{Kind: kind, Host: "retained host", Target: "retained/path"}) == nil {
				t.Fatal("retained invalid coordinates became eligible for enrollment")
			}
		})
	}
	for _, change := range []struct {
		name  string
		apply func(*client.FleetWakeReport)
	}{
		{"project", func(v *client.FleetWakeReport) { v.ProjectID = "foreign" }},
		{"manager-unknown-scan", func(v *client.FleetWakeReport) { v.ScanLimited = nil }},
		{"stored-invalid-target", func(v *client.FleetWakeReport) { v.Items[0].Target = "unsafe target" }},
		{"stored-invalid-host", func(v *client.FleetWakeReport) { v.Items[0].Host = "bad/host" }},
		{"stored-invalid-kind", func(v *client.FleetWakeReport) { v.Items[0].Kind = "unknown" }},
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

func TestFleetWakeReportClientRetainedWorkerIDs(t *testing.T) {
	for _, id := range []string{strings.Repeat("w", 129), strings.Repeat("w", 300)} {
		t.Run(fmt.Sprint(len(id)), func(t *testing.T) {
			until := time.Now().UTC()
			limited := false
			report := client.FleetWakeReport{
				ProjectID: "project-one", Since: until.Add(-time.Hour).Format(time.RFC3339Nano), Until: until.Format(time.RFC3339Nano),
				Items:         []client.FleetWakeReportItem{{WorkerID: id, WorkerName: "Retained worker", Cause: "job.ready", Source: "job.ready", SourceWorkerID: "retained source", RelatedKind: "job", RelatedID: "job-one", SampleResourceID: "job-one", Count: 1, FirstAt: until.Format(time.RFC3339Nano), LastAt: until.Format(time.RFC3339Nano), Flags: []string{}}},
				EventsScanned: 1, ScanLimited: &limited, Coverage: []string{"Retained source only."},
			}
			service := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/api/v1/instance" {
					handshake(w)
					return
				}
				if r.URL.Path != "/api/v1/projects/project-one/wake/report" || r.URL.Query().Get("worker_id") != id || r.Header.Get("X-FC-Worker") != "worker-one" {
					t.Error("retained selector changed the bound worker or query")
				}
				write(w, http.StatusOK, report)
			}))
			defer service.Close()
			c := newClient(t, service)
			got, err := c.FleetWakeReport(t.Context(), client.FleetWakeReportOptions{Hours: 1, WorkerID: id})
			if err != nil || !reflect.DeepEqual(got, report) {
				t.Fatal("retained worker report was refused", got, err)
			}
		})
	}
}

func TestFleetWakeReportClientEscapedRetainedWorkerIDs(t *testing.T) {
	until := time.Now().UTC()
	limited := false
	report := client.FleetWakeReport{
		ProjectID: "project-one", Since: until.Add(-time.Hour).Format(time.RFC3339Nano), Until: until.Format(time.RFC3339Nano),
		ScanLimited: &limited, Coverage: []string{"Retained source only."},
	}
	for i := range 100 {
		report.Items = append(report.Items, client.FleetWakeReportItem{
			WorkerID:   strings.Repeat("<", 4093) + fmt.Sprintf("%03d", i),
			WorkerName: "Retained worker", Cause: "wake_location", Source: "wake_location",
			Configured: true, Kind: "codex", Host: "host", Target: "chat", Flags: []string{},
		})
	}
	raw, err := json.Marshal(report)
	if err != nil || len(raw) <= 512<<10 {
		t.Fatal("fixture does not exceed previous report budget", len(raw), err)
	}
	service := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v1/instance" {
			handshake(w)
			return
		}
		if r.URL.Path == "/api/v1/projects/project-one" {
			write(w, http.StatusOK, client.ProjectSummary{ID: "project-one", Handle: "project-one", Name: "Project", RepositoryID: 1, Repository: "owner/repository"})
			return
		}
		write(w, http.StatusOK, report)
	}))
	defer service.Close()
	c := newClient(t, service)
	got, err := c.FleetWakeReport(t.Context(), client.FleetWakeReportOptions{Hours: 1, Limit: 100})
	if err != nil || !reflect.DeepEqual(got, report) {
		t.Fatalf("valid %d-byte retained wake report refused: %v", len(raw), err)
	}
}

func TestFleetWakeReportClientAuthorizesHandleReceiptWithoutRedirectingConnector(t *testing.T) {
	until := time.Now().UTC()
	limited := false
	report := client.FleetWakeReport{
		ProjectID: "project_canonical", Since: until.Add(-time.Hour).Format(time.RFC3339Nano), Until: until.Format(time.RFC3339Nano),
		Items: []client.FleetWakeReportItem{}, ScanLimited: &limited, Coverage: []string{"Retained source only."},
	}
	summary := client.ProjectSummary{ID: report.ProjectID, Handle: "project-one", Name: "Project", RepositoryID: 1, Repository: "owner/repository"}
	var receipts atomic.Int64
	var refuse bool
	service := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/instance":
			handshake(w)
		case "/api/v1/projects/project-one/wake/report":
			write(w, http.StatusOK, report)
		case "/api/v1/projects/project-one":
			receipts.Add(1)
			if refuse {
				core.WriteError(w, core.Fail("forbidden", "Project read denied.", http.StatusForbidden))
				return
			}
			write(w, http.StatusOK, summary)
		default:
			t.Errorf("unexpected request path: %s", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer service.Close()
	c := newClient(t, service)
	options := client.FleetWakeReportOptions{Hours: 1}
	if got, err := c.FleetWakeReport(t.Context(), options); err != nil || !reflect.DeepEqual(got, report) || receipts.Load() != 1 {
		t.Fatalf("authorized handle did not bind the canonical receipt: %v", err)
	}
	summary.Handle = "another-project"
	if _, err := c.FleetWakeReport(t.Context(), options); err == nil || receipts.Load() != 2 {
		t.Fatal("foreign handle accepted")
	}
	summary.Handle = "project-one"
	refuse = true
	_, err := c.FleetWakeReport(t.Context(), options)
	checkError(t, err, "forbidden")

	identity := binding(t, service.URL).Context
	connector, err := client.NewConnector(t.Context(), identity, service.URL, testToken, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer connector.Close()
	before := receipts.Load()
	if _, err := connector.FleetWakeReport(t.Context(), options); err == nil || receipts.Load() != before {
		t.Fatal("connector tried handle resolution instead of requiring exact identity")
	}
}
