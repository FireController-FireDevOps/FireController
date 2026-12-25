//go:build packaged_smoke && linux

package packagedsmoke

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/core"
	"github.com/FireController-FireDevOps/FireController/internal/reviewexec"
	"github.com/FireController-FireDevOps/FireController/internal/reviews"
	"github.com/FireController-FireDevOps/FireController/internal/server"
)

const (
	busyQueueCount  = 35
	busyQueueMerged = 30
)

// A busy repository merges more PRs inside the recent window than one queue
// page holds. The queue shows only the newest ten, so the head jump and the
// overview head card both find the first open PR on the first page.
func TestPackagedBusyMergedHeadBrowserSmoke(t *testing.T) {
	in := packagedBrowserInput(t, "busy merged head", 45*time.Second)
	deny := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusBadGateway) }))
	t.Cleanup(deny.Close)
	env := []string{"HOME=" + in.private, "TMPDIR=" + in.private, "PATH=", "HTTP_PROXY=" + deny.URL, "HTTPS_PROXY=" + deny.URL, "NO_PROXY=127.0.0.1,localhost"}
	data := filepath.Join(in.private, "data")
	bootstrap := startDaemon(t, in.ctx, in.binary, data, env)
	rawAdmin, err := os.ReadFile(filepath.Join(data, "bootstrap-admin.token"))
	if err != nil || len(bytes.TrimSpace(rawAdmin)) == 0 {
		t.Fatal("disposable bootstrap credential unavailable")
	}
	admin := strings.TrimSpace(string(rawAdmin))
	bootstrap.stop(t)
	project, worker, _, credential := seedAccess(t, in.ctx, data, bootstrap.instance, admin, in.private)
	// Merged roughly every 80 minutes over the last 40 hours: all inside the
	// 48-hour recent window, newest last.
	seedBrowserQueue(t, in, data, bootstrap.instance, project, worker, admin, busyQueueCount, busyQueueMerged, busyQueueCount, func(at time.Time, number int64) time.Time {
		return at.Add(-time.Duration(busyQueueMerged-number) * 80 * time.Minute)
	})
	daemon := startDaemon(t, in.ctx, in.binary, data, env)
	executable, env := playwrightEnvironment(t, env)
	config := map[string]any{
		"origin": "http://" + daemon.address, "project": project, "credential_file": credential,
		"executable": executable, "proxy": deny.URL, "head": busyQueueMerged + 1, "shown": 10,
		// Reads one visit to the overview or the queue may make. Merge reads before raising it.
		"reads_limit": 25,
	}
	output, _ := in.runBrowserDriver(t, "busy_merged_head_browser.mjs", env, config)
	lines := bytes.Split(bytes.TrimSpace(output.bytes()), []byte("\n"))
	var result struct {
		State string `json:"state"`
	}
	t.Logf("busy merged head driver: %s", output.bytes())
	if len(lines) == 0 || json.Unmarshal(lines[len(lines)-1], &result) != nil || result.State != "PASS" {
		t.Fatal("busy repository hid the queue head behind recent merges, or a page made too many reads")
	}
}

// seedBrowserQueue stores count PRs: 1..merged merged at mergedAt, the rest
// open; retained and the last PR carry one finished run.
func seedBrowserQueue(t *testing.T, in browserSmokeInput, data, instance, project, worker, admin string, count, merged, retained int, mergedAt func(time.Time, int64) time.Time) []int64 {
	t.Helper()
	store, err := core.Open(in.ctx, data)
	if err != nil {
		t.Fatal("stopped queue fixture unavailable", err)
	}
	defer store.Close()
	const capability = "queue-browser-fixture"
	engine, err := reviewexec.New(store, []reviewexec.Capability{{ID: capability, Provider: "coderabbit", Account: capability, Channels: []string{"cli"}}}, reviewexec.WithNativeProjection())
	if err != nil {
		t.Fatal(err)
	}
	mux := server.New(store)
	reviews.Register(mux, store)
	engine.Register(mux)
	call := func(path, key string, value any) {
		t.Helper()
		raw, err := json.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}
		r := httptest.NewRequest(http.MethodPost, "/api/v1/projects/"+project+"/reviews"+path, bytes.NewReader(raw)).WithContext(in.ctx)
		r.Header.Set("Authorization", "Bearer "+admin)
		r.Header.Set("X-FC-Instance", instance)
		r.Header.Set("X-FC-Worker", worker)
		r.Header.Set("Idempotency-Key", key)
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, r)
		if w.Code != http.StatusCreated {
			t.Fatalf("large queue seed %s status %d: %s", path, w.Code, w.Body.String())
		}
	}
	at := time.Now().UTC().Truncate(time.Second).Add(-time.Hour)
	var zero int64
	queue := make([]int64, count)
	pulls := make([]reviews.PullInput, count)
	for i := range pulls {
		number := int64(i + 1)
		queue[i] = number
		pull := reviews.PullInput{
			Number: number, Title: fmt.Sprintf("Synthetic queue PR %d", number), State: "open", Complete: true,
			HeadSHA: fmt.Sprintf("%040x", number), BaseRef: "main", BaseSHA: strings.Repeat("b", 40),
			CIState: "unknown", Mergeability: "unknown",
		}
		if number <= int64(merged) {
			pull.State = "merged"
			pull.MergedAt = mergedAt(at, number).Format(time.RFC3339)
		}
		if number == int64(retained) || number == int64(count) {
			pull.Runs = []reviews.RunInput{{
				SourceRunID: fmt.Sprintf("retained-run-%d", number), Channel: "cli", HeadSHA: pull.HeadSHA, Reviewer: "Synthetic reviewer",
				Scope: "full", Outcome: "completed", Attributable: true, Complete: true, Finalized: true,
				StartedAt: at.Add(-time.Minute).Format(time.RFC3339), FinishedAt: at.Format(time.RFC3339),
				Found: 1, Accepted: 1, Findings: []reviews.Finding{{
					SourceFindingID: fmt.Sprintf("synthetic-finding-%d", number), Title: fmt.Sprintf("Retained result for PR %d", number),
					Detail: "Synthetic review evidence.", Severity: "medium", Disposition: "accepted",
				}},
			}}
		}
		pulls[i] = pull
	}
	call("/observations", "seed-large-queue-observation", reviews.ObservationRequest{
		ExpectedRevision: &zero, RepositoryID: 991, Source: capability, ObservedAt: at.Format(time.RFC3339), Queue: pulls,
	})
	call("/execution/configuration", "seed-large-queue-configuration", reviewexec.Configuration{
		ExpectedRevision: &zero, CapabilityID: capability, Mode: "independent", Channels: []string{"cli"}, Queue: queue, Paused: true,
	})
	return queue
}
