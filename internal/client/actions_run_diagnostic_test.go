package client_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/client"
)

func actionsRunSample() client.ActionsRunDiagnostic {
	return client.ActionsRunDiagnostic{ProjectID: "project-one", Repository: "owner/repo", RepositoryID: 20, ObservedAt: "2026-11-17T12:00:00Z", Run: client.ActionsRunDiagnosticRun{ID: 50, CheckSuiteID: 40, WorkflowID: 30, RunNumber: 7, RunAttempt: 2, HeadSHA: strings.Repeat("c", 40), Event: "push", Status: "in_progress", CreatedAt: "2026-11-15T12:00:00Z", UpdatedAt: "2026-11-17T11:00:00Z"}, Limit: 10, Total: 3, Pending: 1, Running: 1, Completed: 1, Omitted: 2, Capacity: "unknown", Completeness: "non_atomic_attempt_jobs", Jobs: []client.ActionsRunDiagnosticJob{{ID: 1, CheckRunID: 101, Name: "executing", Status: "in_progress", StartedAt: "2026-11-17T11:00:00Z"}}}
}
func TestActionsRunDiagnosticClientExactReadDefaultsAndInvalidInputs(t *testing.T) {
	var calls atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v1/instance" {
			handshake(w)
			return
		}
		calls.Add(1)
		if r.URL.Path != "/api/v1/projects/project-one/reviews/actions-run/observe" || r.Method != http.MethodPost || r.URL.RawQuery != "" || r.Header.Get("Idempotency-Key") != "" || r.Header.Get("X-FC-Worker") != "worker-one" || r.Header.Get("Authorization") != "Bearer "+testToken {
			t.Error("unbound or mutating request")
		}
		var args client.ActionsRunDiagnosticOptions
		if json.NewDecoder(r.Body).Decode(&args) != nil || args.RunID != 50 || args.RunAttempt != 2 || args.Limit != 10 {
			t.Error("selector changed", args)
		}
		write(w, 200, actionsRunSample())
	}))
	defer server.Close()
	c := newClient(t, server)
	got, err := c.ActionsRun(t.Context(), client.ActionsRunDiagnosticOptions{RunID: 50, RunAttempt: 2})
	if err != nil || !reflect.DeepEqual(got, actionsRunSample()) || calls.Load() != 1 {
		t.Fatal(got, err, calls.Load())
	}
	for _, args := range []client.ActionsRunDiagnosticOptions{{}, {RunID: 50}, {RunAttempt: 2}, {RunID: -1, RunAttempt: 2}, {RunID: 50, RunAttempt: -1}, {RunID: 50, RunAttempt: 2, Limit: -1}, {RunID: 50, RunAttempt: 2, Limit: 21}} {
		if _, err := c.ActionsRun(t.Context(), args); err == nil {
			t.Fatal("invalid options accepted", args)
		}
	}
	for _, limit := range []int{-1, 21} {
		args := client.ActionsRunDiagnosticOptions{RunID: 50, RunAttempt: 2, Limit: limit}
		validationErr := client.ValidateActionsRunDiagnosticOptions(args)
		_, runErr := c.ActionsRun(t.Context(), args)
		checkError(t, validationErr, "validation_failed")
		checkError(t, runErr, "validation_failed")
		if !reflect.DeepEqual(runErr, validationErr) || validationErr.(*client.Error).Action != "Use positive run and attempt IDs and a limit from 1 to 20, or use 0 for the default of 10." {
			t.Fatal("validation differed by entry point", validationErr, runErr)
		}
	}
	if calls.Load() != 1 {
		t.Fatal("invalid options reached API")
	}
}
func TestActionsRunDiagnosticClientPreservesPaddedJobName(t *testing.T) {
	sample := actionsRunSample()
	sample.Jobs[0].Name = " build "
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v1/instance" {
			handshake(w)
			return
		}
		write(w, 200, sample)
	}))
	defer server.Close()
	got, err := newClient(t, server).ActionsRun(t.Context(), client.ActionsRunDiagnosticOptions{RunID: 50, RunAttempt: 2})
	if err != nil || !reflect.DeepEqual(got, sample) {
		t.Fatal(got, err)
	}
}

func TestActionsRunDiagnosticClientRefusesInvalidFacts(t *testing.T) {
	cases := map[string]func(*client.ActionsRunDiagnostic){
		"project": func(v *client.ActionsRunDiagnostic) { v.ProjectID = "foreign" }, "repo": func(v *client.ActionsRunDiagnostic) { v.Repository = "foreign/path/extra" }, "repo_id": func(v *client.ActionsRunDiagnostic) { v.RepositoryID = 0 }, "run": func(v *client.ActionsRunDiagnostic) { v.Run.ID++ }, "attempt": func(v *client.ActionsRunDiagnostic) { v.Run.RunAttempt++ }, "suite": func(v *client.ActionsRunDiagnostic) { v.Run.CheckSuiteID = 0 }, "workflow": func(v *client.ActionsRunDiagnostic) { v.Run.WorkflowID = 0 }, "number": func(v *client.ActionsRunDiagnostic) { v.Run.RunNumber = 0 }, "head": func(v *client.ActionsRunDiagnostic) { v.Run.HeadSHA = "wrong" }, "event": func(v *client.ActionsRunDiagnostic) { v.Run.Event = "bad\nevent" }, "run_state": func(v *client.ActionsRunDiagnostic) { v.Run.Status = "unknown" }, "run_conclusion": func(v *client.ActionsRunDiagnostic) { v.Run.Conclusion = "success" }, "observation": func(v *client.ActionsRunDiagnostic) { v.ObservedAt = "wrong" }, "future_run": func(v *client.ActionsRunDiagnostic) { v.Run.UpdatedAt = "2027-01-01T00:00:00Z" }, "counts": func(v *client.ActionsRunDiagnostic) { v.Total++ }, "omitted": func(v *client.ActionsRunDiagnostic) { v.Omitted-- }, "negative": func(v *client.ActionsRunDiagnostic) { v.Pending = -1 }, "over_capacity": func(v *client.ActionsRunDiagnostic) { v.Total = 801; v.Pending = 799; v.Omitted = 800 }, "limit": func(v *client.ActionsRunDiagnostic) { v.Limit++ }, "capacity": func(v *client.ActionsRunDiagnostic) { v.Capacity = "available" }, "marker": func(v *client.ActionsRunDiagnostic) { v.Completeness = "atomic" }, "nil_jobs": func(v *client.ActionsRunDiagnostic) { v.Jobs = nil }, "job_id": func(v *client.ActionsRunDiagnostic) { v.Jobs[0].ID = 0 }, "check_id": func(v *client.ActionsRunDiagnostic) { v.Jobs[0].CheckRunID = 0 }, "job_name": func(v *client.ActionsRunDiagnostic) { v.Jobs[0].Name = "bad\nname" }, "job_name_blank": func(v *client.ActionsRunDiagnostic) { v.Jobs[0].Name = "   " }, "job_state": func(v *client.ActionsRunDiagnostic) { v.Jobs[0].Status = "unknown" }, "job_conclusion": func(v *client.ActionsRunDiagnostic) { v.Jobs[0].Conclusion = "success" }, "missing_start": func(v *client.ActionsRunDiagnostic) { v.Jobs[0].StartedAt = "" }, "bad_time": func(v *client.ActionsRunDiagnostic) { v.Jobs[0].StartedAt = "wrong" },
		"future_executing_start": func(v *client.ActionsRunDiagnostic) { v.Jobs[0].StartedAt = "2027-01-01T00:00:00Z" },
		"duplicate_check": func(v *client.ActionsRunDiagnostic) {
			j := v.Jobs[0]
			j.ID++
			v.Jobs = append(v.Jobs, j)
			v.Omitted--
			v.Running++
			v.Pending--
		}, "unordered": func(v *client.ActionsRunDiagnostic) {
			j := v.Jobs[0]
			j.ID = 2
			j.CheckRunID = 102
			v.Jobs = append([]client.ActionsRunDiagnosticJob{j}, v.Jobs...)
			v.Omitted--
			v.Running++
			v.Pending--
		},
	}
	for name, edit := range cases {
		t.Run(name, func(t *testing.T) {
			var calls atomic.Int64
			v := actionsRunSample()
			edit(&v)
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/api/v1/instance" {
					handshake(w)
					return
				}
				calls.Add(1)
				write(w, 200, v)
			}))
			defer server.Close()
			got, err := newClient(t, server).ActionsRun(t.Context(), client.ActionsRunDiagnosticOptions{RunID: 50, RunAttempt: 2})
			checkError(t, err, "invalid_response")
			if !reflect.DeepEqual(got, client.ActionsRunDiagnostic{}) || calls.Load() != 1 {
				t.Fatal("partial result/retry", got, calls.Load())
			}
		})
	}
}
func TestActionsRunDiagnosticClientRefusesDuplicateJobIDAcrossStatusGroups(t *testing.T) {
	for _, duplicate := range []bool{false, true} {
		name := "distinct_job_ids"
		if duplicate {
			name = "duplicate_job_id"
		}
		t.Run(name, func(t *testing.T) {
			sample := actionsRunSample()
			completed := client.ActionsRunDiagnosticJob{
				ID: 2, CheckRunID: 102, Name: "finished", Status: "completed", Conclusion: "success",
				StartedAt: "2026-11-17T10:00:00Z", CompletedAt: "2026-11-17T10:30:00Z",
			}
			if duplicate {
				completed.ID = sample.Jobs[0].ID
			}
			sample.Jobs = append(sample.Jobs, completed)
			sample.Omitted--
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/api/v1/instance" {
					handshake(w)
					return
				}
				write(w, 200, sample)
			}))
			defer server.Close()

			got, err := newClient(t, server).ActionsRun(t.Context(), client.ActionsRunDiagnosticOptions{RunID: 50, RunAttempt: 2})
			if duplicate {
				checkError(t, err, "invalid_response")
				if !reflect.DeepEqual(got, client.ActionsRunDiagnostic{}) {
					t.Fatal("partial result", got)
				}
			} else if err != nil || !reflect.DeepEqual(got, sample) {
				t.Fatal("valid jobs in different status groups were rejected", got, err)
			}
		})
	}
}
func TestActionsRunDiagnosticClientOrdersCompletedJobsByConclusionClass(t *testing.T) {
	for _, tc := range []struct {
		name         string
		summaryFirst bool
		sameClass    bool
		valid        bool
	}{
		{name: "failure before lower-ID success", valid: true},
		{name: "success before failure", summaryFirst: true},
		{name: "descending IDs in same class", sameClass: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sample := actionsRunSample()
			sample.Pending, sample.Running, sample.Completed, sample.Omitted = 0, 0, 3, 1
			failed := client.ActionsRunDiagnosticJob{
				ID: 9, CheckRunID: 109, Name: "failed", Status: "completed", Conclusion: "failure",
				CompletedAt: "2026-11-17T10:30:00Z",
			}
			finished := client.ActionsRunDiagnosticJob{
				ID: 2, CheckRunID: 102, Name: "finished", Status: "completed", Conclusion: "success",
				CompletedAt: "2026-11-17T10:30:00Z",
			}
			if tc.sameClass {
				finished.Conclusion = "timed_out"
			}
			sample.Jobs = []client.ActionsRunDiagnosticJob{failed, finished}
			if tc.summaryFirst {
				sample.Jobs[0], sample.Jobs[1] = sample.Jobs[1], sample.Jobs[0]
			}
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/api/v1/instance" {
					handshake(w)
					return
				}
				write(w, 200, sample)
			}))
			defer server.Close()
			got, err := newClient(t, server).ActionsRun(t.Context(), client.ActionsRunDiagnosticOptions{RunID: 50, RunAttempt: 2})
			if !tc.valid {
				checkError(t, err, "invalid_response")
				if !reflect.DeepEqual(got, client.ActionsRunDiagnostic{}) {
					t.Fatal("partial result", got)
				}
			} else if err != nil || !reflect.DeepEqual(got, sample) {
				t.Fatal("engine ordering rejected", got, err)
			}
		})
	}
}

func TestActionsRunDiagnosticClientPreservesCancelledSyntheticStartWithoutVerdict(t *testing.T) {
	v := actionsRunSample()
	v.Run.Status = "completed"
	v.Run.Conclusion = "cancelled"
	v.Pending, v.Running, v.Completed = 0, 0, 3
	v.Jobs[0].Status = "completed"
	v.Jobs[0].Conclusion = "cancelled"
	v.Jobs[0].StartedAt = "2026-11-17T13:00:00Z"
	v.Jobs[0].CompletedAt = "2026-11-17T11:00:00Z"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v1/instance" {
			handshake(w)
			return
		}
		write(w, 200, v)
	}))
	defer server.Close()
	got, err := newClient(t, server).ActionsRun(t.Context(), client.ActionsRunDiagnosticOptions{RunID: 50, RunAttempt: 2})
	if err != nil || !reflect.DeepEqual(got, v) {
		t.Fatal("canonical timestamps changed", got, err)
	}
}
func TestActionsRunDiagnosticClientNeverRetriesRefusalOrMalformedBody(t *testing.T) {
	type testCase struct {
		name   string
		status int
		body   string
	}
	cases := []testCase{
		{"invalid facts", 200, `{"broken":true}`},
		{"invalid JSON", 200, `{"broken":`},
	}
	for _, status := range []int{401, 403, 429, 502, 503, 504} {
		cases = append(cases, testCase{http.StatusText(status), status, `{"broken":true}`})
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var calls atomic.Int64
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/api/v1/instance" {
					handshake(w)
					return
				}
				calls.Add(1)
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.body))
			}))
			defer server.Close()
			got, err := newClient(t, server).ActionsRun(t.Context(), client.ActionsRunDiagnosticOptions{RunID: 50, RunAttempt: 2})
			if tc.status == http.StatusOK {
				checkError(t, err, "invalid_response")
			}
			if err == nil || calls.Load() != 1 || !reflect.DeepEqual(got, client.ActionsRunDiagnostic{}) {
				t.Fatal("bad result/retry", got, err, calls.Load())
			}
		})
	}
}

func TestActionsJobLogValidatesResponseAndPreservesSupportedPages(t *testing.T) {
	offset, next, negative, zero := int64(12), int64(25), int64(-1), int64(0)
	for _, tc := range []struct {
		name   string
		paged  bool
		mutate func(*client.ActionsJobLog)
	}{
		{"empty excerpts", false, func(v *client.ActionsJobLog) { v.FailureLines = &zero }},
		{"excerpt resume", false, func(v *client.ActionsJobLog) { v.ResumeOffset = &next }},
		{"empty EOF page", true, nil},
		{"empty bounded fragment", true, func(v *client.ActionsJobLog) { v.NextOffset = &next }},
		{"align to complete line", true, func(v *client.ActionsJobLog) { v.Page.Offset = 15; v.Page.Text = "hello"; v.NextOffset = &next }},
		{"missing repository", false, func(v *client.ActionsJobLog) { v.Repository = "" }},
		{"bad repository ID", false, func(v *client.ActionsJobLog) { v.RepositoryID = 0 }},
		{"missing time", false, func(v *client.ActionsJobLog) { v.ObservedAt = "" }},
		{"bad time", false, func(v *client.ActionsJobLog) { v.ObservedAt = "yesterday" }},
		{"negative scanned bytes", false, func(v *client.ActionsJobLog) { v.ScannedBytes = -1 }},
		{"negative failures", false, func(v *client.ActionsJobLog) { v.FailureLines = &negative }},
		{"negative resume", false, func(v *client.ActionsJobLog) { v.ResumeOffset = &negative }},
		{"negative next", true, func(v *client.ActionsJobLog) { v.NextOffset = &negative }},
		{"negative page", true, func(v *client.ActionsJobLog) { v.Page.Offset = -1 }},
		{"page before request", true, func(v *client.ActionsJobLog) { v.Page.Offset = offset - 1 }},
		{"cursor does not advance", true, func(v *client.ActionsJobLog) { v.NextOffset = &offset }},
		{"missing page", true, func(v *client.ActionsJobLog) { v.Page = nil }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out := client.ActionsJobLog{ProjectID: "project-one", Repository: "owner/repo", RepositoryID: 20, ObservedAt: "2026-11-17T12:00:00Z", JobID: 50}
			o := client.ActionsJobLogOptions{JobID: 50}
			if tc.paged {
				out.Page = &client.ActionsJobLogText{Offset: offset}
				o.Offset = &offset
			}
			if tc.mutate != nil {
				tc.mutate(&out)
			}
			var calls atomic.Int64
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/api/v1/instance" {
					handshake(w)
					return
				}
				calls.Add(1)
				write(w, 200, out)
			}))
			defer server.Close()
			got, err := newClient(t, server).ActionsJobLog(t.Context(), o)
			switch tc.name {
			case "empty excerpts", "excerpt resume", "empty EOF page", "empty bounded fragment", "align to complete line":
				if err != nil || !reflect.DeepEqual(got, out) {
					t.Fatal("valid response changed", got, err)
				}
			default:
				checkError(t, err, "invalid_response")
				if !reflect.DeepEqual(got, client.ActionsJobLog{}) {
					t.Fatal("partial result", got)
				}
			}
			if calls.Load() != 1 {
				t.Fatal("unexpected retries", calls.Load())
			}
		})
	}
}

func TestActionsRunDiagnosticClientSendsWaitAndAcceptsTimeoutOnlyForOne(t *testing.T) {
	var sent atomic.Value
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v1/instance" {
			handshake(w)
			return
		}
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		sent.Store(body)
		sample := actionsRunSample()
		sample.TimedOut = true
		write(w, 200, sample)
	}))
	defer server.Close()
	c := newClient(t, server)
	got, err := c.ActionsRun(t.Context(), client.ActionsRunDiagnosticOptions{RunID: 50, RunAttempt: 2, WaitSeconds: 60})
	if err != nil || !got.TimedOut || sent.Load().(map[string]any)["wait_seconds"] != float64(60) {
		t.Fatal(got, err, sent.Load())
	}
	if _, err := c.ActionsRun(t.Context(), client.ActionsRunDiagnosticOptions{RunID: 50, RunAttempt: 2}); err == nil {
		t.Fatal("timed_out accepted without a wait")
	}
	if _, present := sent.Load().(map[string]any)["wait_seconds"]; present {
		t.Fatal("a plain read must stay valid for an older server")
	}
	for _, wait := range []int{-1, 901} {
		if _, err := c.ActionsRun(t.Context(), client.ActionsRunDiagnosticOptions{RunID: 50, RunAttempt: 2, WaitSeconds: wait}); err == nil {
			t.Fatal("wait outside 0-900 accepted", wait)
		}
	}
}

func TestActionsRunBudgetIncludesSetupOnlyForWaits(t *testing.T) {
	for _, tc := range []struct{ wait, seconds int }{{0, 25}, {1, 46}, {70, 115}, {900, 945}} {
		if got := client.ActionsRunBudget(tc.wait); got != time.Duration(tc.seconds)*time.Second {
			t.Errorf("wait %d got %v, want %ds", tc.wait, got, tc.seconds)
		}
	}
}
