package reviewprovider

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestObserveActionsRunAttemptExactTenGETBoundaryAndSafeFacts(t *testing.T) {
	var calls, metadata, finalUpdated atomic.Int64
	var origin string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.Method != "GET" || r.Header.Get("Authorization") != "Bearer synthetic-secret" {
			t.Error("not exact authenticated read")
		}
		switch r.URL.Path {
		case actionsCurrentPath:
			if r.URL.RawQuery != "" {
				t.Error("unexpected metadata selector")
			}
			run := actionsRunFixture()
			if metadata.Add(1) == 2 {
				updated := time.Now().UTC().Add(2 * time.Second)
				finalUpdated.Store(updated.UnixNano())
				run["updated_at"] = updated.Format(time.RFC3339Nano)
			}
			_ = json.NewEncoder(w).Encode(run)
		case actionsJobsPath:
			page, _ := strconv.Atoi(r.URL.Query().Get("page"))
			if page < 1 || page > 8 || r.URL.Query().Get("per_page") != "100" || len(r.URL.Query()) != 2 {
				t.Error("job selector escaped", r.URL.String())
			}
			rows := []map[string]any{}
			for i := 0; i < 100; i++ {
				rows = append(rows, actionsJobFixture(int64(page*100+i)))
			}
			if page < 8 {
				w.Header().Set("Link", fmt.Sprintf("<%s%s?page=%d&per_page=100>; rel=next", origin, actionsJobsPath, page+1))
			}
			_ = json.NewEncoder(w).Encode(actionsEnvelope("jobs", rows, 800))
		default:
			t.Error("unexpected discovery or mutation", r.URL.String())
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	origin = server.URL
	before := time.Now()
	got, err := testGitHub(server, "synthetic-secret").ObserveActionsRunAttempt(t.Context(), "owner/repo", 20, 50, 2)
	if err != nil || calls.Load() != 10 || metadata.Load() != 2 || len(got.Jobs) != 800 || got.Run.ID != 50 || got.Run.RepositoryID != 20 || got.Run.RunAttempt != 2 || got.Run.RunNumber != 7 || got.Run.WorkflowID != 30 || got.Run.CheckSuiteID != 40 || got.Run.HeadSHA != actionsHead || got.Run.UpdatedAt.UnixNano() != finalUpdated.Load() || got.ObservedAt.Before(before) || got.ObservedAt.After(time.Now()) {
		t.Fatal(got, err, calls.Load())
	}
	raw, _ := json.Marshal(got)
	for _, private := range []string{"PRIVATE_LOG_URL", "PRIVATE_RUNNER", "synthetic-secret", "head_repository"} {
		if strings.Contains(string(raw), private) {
			t.Fatal("private data leaked", private)
		}
	}
}

func TestObserveActionsRunAttemptRefusesChangedOrInvalidIdentity(t *testing.T) {
	for _, phase := range []int64{0, 1, 2} {
		for name, change := range map[string]func(map[string]any){
			"run": func(r map[string]any) { r["id"] = 51 }, "repository ID": func(r map[string]any) { r["repository"] = map[string]any{"id": 21, "full_name": "owner/repo"} }, "repository name": func(r map[string]any) { r["repository"] = map[string]any{"id": 20, "full_name": "other/repo"} }, "attempt": func(r map[string]any) { r["run_attempt"] = 3 }, "workflow": func(r map[string]any) { r["workflow_id"] = 31 }, "run number": func(r map[string]any) { r["run_number"] = 8 }, "suite": func(r map[string]any) { r["check_suite_id"] = 41 }, "head": func(r map[string]any) { r["head_sha"] = strings.Repeat("b", 40) }, "event": func(r map[string]any) { r["event"] = "push" }, "created": func(r map[string]any) { r["created_at"] = "2025-12-31T23:59:00Z" }, "status": func(r map[string]any) { r["status"] = "in_progress"; r["conclusion"] = nil }, "conclusion": func(r map[string]any) { r["conclusion"] = "failure" }, "invalid state": func(r map[string]any) { r["status"] = "unknown" }, "missing field": func(r map[string]any) { delete(r, "run_number") },
		} {
			if phase != 2 && name != "run" && name != "repository ID" && name != "repository name" && name != "attempt" && name != "invalid state" && name != "missing field" {
				continue
			}
			t.Run(fmt.Sprintf("%d/%s", phase, name), func(t *testing.T) {
				var metadata, jobs atomic.Int64
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					if r.URL.Path == actionsCurrentPath {
						run := actionsRunFixture()
						if count := metadata.Add(1); phase == 0 || count == phase {
							change(run)
						}
						_ = json.NewEncoder(w).Encode(run)
						return
					}
					if r.URL.Path != actionsJobsPath {
						t.Error("unexpected path", r.URL.Path)
					}
					jobs.Add(1)
					_ = json.NewEncoder(w).Encode(actionsEnvelope("jobs", []map[string]any{}, 0))
				}))
				defer server.Close()
				got, err := testGitHub(server, "").ObserveActionsRunAttempt(t.Context(), "owner/repo", 20, 50, 2)
				want := "provider_invalid_response"
				if name == "status" || name == "conclusion" {
					want = "provider_observation_changed"
				}
				if !hasCode(err, want) || !reflect.DeepEqual(got, ActionsRunObservation{}) {
					t.Fatal("mismatch credited", got, err)
				}
				if phase != 2 && (jobs.Load() != 0 || metadata.Load() != 1) {
					t.Fatalf("unvalidated initial identity reached further reads, jobs=%d metadata=%d", jobs.Load(), metadata.Load())
				}
			})
		}
	}
}

func TestObserveActionsRunAttemptChecksBothJobTimestampsAgainstObservation(t *testing.T) {
	for _, tc := range []struct {
		name       string
		start, end time.Duration
		want       bool
	}{
		{"job within allowance", 1 * time.Second, 2 * time.Second, true},
		{"completion outside allowance", time.Second, time.Minute, false},
		{"start outside allowance", time.Minute, 2 * time.Second, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case actionsCurrentPath:
					_ = json.NewEncoder(w).Encode(actionsRunFixture())
				case actionsJobsPath:
					row := actionsJobFixture(70)
					now := time.Now().UTC()
					row["started_at"] = now.Add(tc.start).Format(time.RFC3339Nano)
					row["completed_at"] = now.Add(tc.end).Format(time.RFC3339Nano)
					if tc.start > tc.end {
						// GitHub can report reversed times for an ordinary canceled job.
						row["conclusion"] = "cancelled"
					}
					_ = json.NewEncoder(w).Encode(actionsEnvelope("jobs", []map[string]any{row}, 1))
				default:
					http.NotFound(w, r)
				}
			}))
			defer server.Close()

			got, err := testGitHub(server, "synthetic-secret").ObserveActionsRunAttempt(t.Context(), "owner/repo", 20, 50, 2)
			if tc.want {
				if err != nil || len(got.Jobs) != 1 || got.Jobs[0].ID != 70 {
					t.Fatal(got, err)
				}
				return
			}
			var failure *Error
			if !errors.As(err, &failure) || failure.Code != "provider_invalid_response" || got.Jobs != nil {
				t.Fatal(got, err)
			}
		})
	}
}

func TestObserveActionsRunAttemptJobBoundsAndMalformedRows(t *testing.T) {
	for _, mode := range []string{"801 total", "ninth page", "partial", "moving total", "duplicate jobs", "duplicate checks", "wrong run", "wrong attempt", "foreign URL", "null jobs"} {
		t.Run(mode, func(t *testing.T) {
			var calls atomic.Int64
			var origin string
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				if r.URL.Path == actionsCurrentPath {
					_ = json.NewEncoder(w).Encode(actionsRunFixture())
					return
				}
				if r.URL.Path != actionsJobsPath {
					t.Error("unexpected path", r.URL.Path)
				}
				page, _ := strconv.Atoi(r.URL.Query().Get("page"))
				rows := []map[string]any{actionsJobFixture(int64(page))}
				total := 1
				switch mode {
				case "801 total":
					total = 801
					w.Header().Set("Link", originLink(origin, page+1))
				case "ninth page":
					total = 9
					w.Header().Set("Link", fmt.Sprintf("<%s%s?page=%d&per_page=100>; rel=next", origin, actionsJobsPath, page+1))
					if page > 8 {
						t.Error("ninth request escaped bound")
					}
				case "partial":
					total = 2
				case "moving total":
					// The two returned jobs match the final count, so only
					// the inconsistent first-page total rejects this fixture.
					total = 2
					if page == 1 {
						total = 3
						w.Header().Set("Link", originLink(origin, 2))
					}
				case "duplicate jobs":
					rows = append(rows, actionsJobFixture(int64(page)))
					total = 2
				case "duplicate checks":
					second := actionsJobFixture(2)
					second["check_run_url"] = rows[0]["check_run_url"]
					rows = append(rows, second)
					total = 2
				case "wrong run":
					rows[0]["run_id"] = 51
				case "wrong attempt":
					rows[0]["run_attempt"] = 3
				case "foreign URL":
					rows[0]["check_run_url"] = "https://other.invalid/repos/owner/repo/check-runs/1001"
				case "null jobs":
					rows = nil
					total = 0
				}
				_ = json.NewEncoder(w).Encode(actionsEnvelope("jobs", rows, total))
			}))
			defer server.Close()
			origin = server.URL
			got, err := testGitHub(server, "").ObserveActionsRunAttempt(t.Context(), "owner/repo", 20, 50, 2)
			if err == nil || !reflect.DeepEqual(got, ActionsRunObservation{}) || calls.Load() > 9 {
				t.Fatal("partial inventory credited or bound exceeded", got, err, calls.Load())
			}
			if mode == "801 total" && calls.Load() != 2 {
				t.Fatal("oversize inventory did not stop after initial metadata and jobs", calls.Load())
			}
			if mode == "ninth page" && calls.Load() != 9 {
				t.Fatal("did not exercise eight page refusal", calls.Load())
			}
		})
	}
}
func originLink(origin string, page int) string {
	return fmt.Sprintf("<%s%s?page=%d&per_page=100>; rel=next", origin, actionsJobsPath, page)
}

func TestObserveActionsRunAttemptCancellationAndSelectorRefusal(t *testing.T) {
	var calls atomic.Int64
	jobsStarted := make(chan struct{}, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.URL.Path == actionsCurrentPath {
			_ = json.NewEncoder(w).Encode(actionsRunFixture())
			return
		}
		if r.URL.Path != actionsJobsPath {
			t.Error("unexpected request before cancellation")
			http.NotFound(w, r)
			return
		}
		select {
		case jobsStarted <- struct{}{}:
		default:
		}
		<-r.Context().Done()
	}))
	defer server.Close()
	g := testGitHub(server, "")
	for _, tc := range []struct {
		repo                 string
		repoID, run, attempt int64
	}{{"bad/path/extra", 20, 50, 2}, {"owner/repo", 0, 50, 2}, {"owner/repo", 20, 0, 2}, {"owner/repo", 20, 50, 0}} {
		got, err := g.ObserveActionsRunAttempt(t.Context(), tc.repo, tc.repoID, tc.run, tc.attempt)
		if err == nil || !reflect.DeepEqual(got, ActionsRunObservation{}) {
			t.Fatal(got, err)
		}
	}
	if _, err := g.ObserveActionsRunAttempt(nil, "owner/repo", 20, 50, 2); err == nil {
		t.Fatal("nil context accepted")
	}
	if calls.Load() != 0 {
		t.Fatal("invalid selectors made requests")
	}
	var absent *GitHub
	if _, err := absent.ObserveActionsRunAttempt(t.Context(), "owner/repo", 20, 50, 2); err == nil {
		t.Fatal("nil adapter accepted")
	}
	// Keep the synchronization timeout independent of the cancellation being tested.
	watchdog, stopWatchdog := context.WithTimeout(t.Context(), 5*time.Second)
	defer stopWatchdog()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	type callResult struct {
		observation ActionsRunObservation
		err         error
	}
	result := make(chan callResult, 1)
	go func() {
		got, err := g.ObserveActionsRunAttempt(ctx, "owner/repo", 20, 50, 2)
		result <- callResult{got, err}
	}()
	select {
	case <-jobsStarted:
		cancel()
	case completed := <-result:
		t.Fatal("read returned before the jobs request", completed)
	case <-watchdog.Done():
		t.Fatal("jobs request did not start", watchdog.Err())
	}
	select {
	case completed := <-result:
		if completed.err == nil || !reflect.DeepEqual(completed.observation, ActionsRunObservation{}) || calls.Load() != 2 {
			t.Fatal("cancellation did not stop the exact read", completed, calls.Load())
		}
	case <-watchdog.Done():
		t.Fatal("read did not return after cancellation", watchdog.Err())
	}
	ctx2, stop := context.WithCancel(t.Context())
	stop()
	got, err := g.ObserveActionsRunAttempt(ctx2, "owner/repo", 20, 50, 2)
	if err == nil || !reflect.DeepEqual(got, ActionsRunObservation{}) || calls.Load() != 2 {
		t.Fatal("cancelled call reached provider", got, err, calls.Load())
	}
}

func TestObserveActionsRunAttemptSharedDeadlineAndEmptyQueuedInventory(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == actionsCurrentPath {
			run := actionsRunFixture()
			run["status"] = "queued"
			run["conclusion"] = nil
			_ = json.NewEncoder(w).Encode(run)
			return
		}
		if r.URL.Path != actionsJobsPath {
			t.Error("unexpected resource")
		}
		_ = json.NewEncoder(w).Encode(actionsEnvelope("jobs", []map[string]any{}, 0))
	}))
	defer server.Close()
	g := testGitHub(server, "")
	g.httpClient.Timeout = 0 // Inspect shared aggregate context, independent of per-request transport caps.
	underlying := g.httpClient.Transport
	var deadlines []time.Time
	g.httpClient.Transport = actionsRoundTrip(func(r *http.Request) (*http.Response, error) {
		deadline, ok := r.Context().Deadline()
		if !ok {
			t.Error("missing deadline")
		}
		deadlines = append(deadlines, deadline)
		return underlying.RoundTrip(r)
	})
	start := time.Now()
	got, err := g.ObserveActionsRunAttempt(t.Context(), "owner/repo", 20, 50, 2)
	if err != nil || got.Run.Status != "queued" || got.Run.Conclusion != "" || got.Jobs == nil || len(got.Jobs) != 0 || len(deadlines) != 3 {
		t.Fatal(got, err, deadlines)
	}
	for _, deadline := range deadlines {
		if !deadline.Equal(deadlines[0]) || deadline.Before(start.Add(14*time.Second)) || deadline.After(time.Now().Add(15*time.Second)) {
			t.Fatal("aggregate deadline reset", deadlines)
		}
	}
}

func TestObserveActionsRunAttemptPreservesReversedCancelledJobTimestamps(t *testing.T) {
	for _, conclusion := range []string{"cancelled", "failure", "success"} {
		t.Run(conclusion, func(t *testing.T) {
			const start, end = "2026-01-01T00:03:00Z", "2026-01-01T00:02:00Z"
			var jobReads atomic.Int64
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case actionsRunsPath:
					_ = json.NewEncoder(w).Encode(actionsEnvelope("workflow_runs", []map[string]any{actionsRunFixture()}, 1))
				case actionsCurrentPath:
					_ = json.NewEncoder(w).Encode(actionsRunFixture())
				case actionsJobsPath:
					jobReads.Add(1)
					job := actionsJobFixture(77)
					job["status"], job["conclusion"] = "completed", conclusion
					job["started_at"], job["completed_at"] = start, end
					job["name"] = "build\tlinux\r\nstep"
					_ = json.NewEncoder(w).Encode(actionsEnvelope("jobs", []map[string]any{job}, 1))
				default:
					http.NotFound(w, r)
				}
			}))
			defer server.Close()
			github := testGitHub(server, "")
			got, err := github.ObserveActionsRunAttempt(t.Context(), "owner/repo", 20, 50, 2)
			if conclusion == "cancelled" {
				if err != nil || len(got.Jobs) != 1 || got.Jobs[0].Conclusion != conclusion || got.Jobs[0].Name != "build linux step" ||
					got.Jobs[0].StartedAt.Format(time.RFC3339) != start || got.Jobs[0].CompletedAt.Format(time.RFC3339) != end {
					t.Fatal("cancelled provider facts not preserved", got, err)
				}
				_, err = github.CurrentActionsAttempt(t.Context(), "owner/repo", actionsHead, 40)
				if err == nil || jobReads.Load() != 2 {
					t.Fatal("non-diagnostic inventory did not reject the reversed job row", err, jobReads.Load())
				}
			} else if err == nil || !reflect.DeepEqual(got, ActionsRunObservation{}) {
				t.Fatal("invalid interval credited", got, err)
			}
		})
	}
}

func TestDiagnosticNextLineLabelKeepsRawIdentity(t *testing.T) {
	raw, err := json.Marshal(actionsJobFixture(1))
	if err != nil {
		t.Fatal(err)
	}
	var job githubActionsJob
	if err := json.Unmarshal(raw, &job); err != nil {
		t.Fatal(err)
	}
	run := githubActionsRun{ID: job.RunID, RunAttempt: 2, HeadSHA: job.HeadSHA}
	job.Name = "build\u0085linux"
	got, ok := normalizeActionsJob(job, "owner/repo", run, true)
	if !ok || got.Name != "build linux" || got.IdentityName != job.Name {
		t.Fatalf("normalization changed identity: %+v %t", got, ok)
	}
	if _, ok := NormalizeActionsDiagnosticJobLabel("build\u0086linux"); ok {
		t.Fatal("unrelated control accepted")
	}
}
