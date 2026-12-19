package reviewprovider

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"
)

type ciMainOrderRoundTrip func(*http.Request) (*http.Response, error)

func (f ciMainOrderRoundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestCIMainCurrentAttemptPrecedesHistoryUnderSharedLimit(t *testing.T) {
	inventory := latestActionsFixture()
	newest := latestActionsRun(70, 30, 2)
	older := latestActionsRun(69, 30, 1)
	main := latestActionsRun(71, 40, 1)
	main.Status, main.Conclusion = "in_progress", ""
	inventory.Runs = []ActionsHeadRun{newest, older, main}
	newestProof := ActionsAttempt{
		State: "complete", Repository: newest.Repository, RepositoryID: newest.RepositoryID, HeadSHA: newest.HeadSHA,
		CheckSuiteID: newest.CheckSuiteID, RunID: newest.ID, WorkflowID: newest.WorkflowID, RunAttempt: newest.RunAttempt,
		RunNumber: newest.RunNumber, Event: newest.Event, Status: newest.Status, Conclusion: newest.Conclusion,
		ObservedAt: inventory.ObservedAt, Jobs: []ActionsJob{{ID: 901, CheckRunID: 902, Name: "Build", HeadSHA: newest.HeadSHA,
			Status: "completed", Conclusion: "skipped", StartedAt: newest.CreatedAt, CompletedAt: newest.UpdatedAt}},
	}
	if _, proven, canExtend := ciWorkflowFailureThroughSkips([]ActionsHeadRun{newest}, []ActionsAttempt{newestProof}); proven || !canExtend {
		t.Fatal("fixture must require historical fallback")
	}
	runs := actionsRunFixture()
	runs["id"], runs["check_suite_id"], runs["workflow_id"], runs["run_number"], runs["run_attempt"] = main.ID, main.CheckSuiteID, main.WorkflowID, main.RunNumber, main.RunAttempt
	runs["head_sha"], runs["event"], runs["status"], runs["conclusion"] = main.HeadSHA, main.Event, main.Status, nil
	runs["created_at"], runs["updated_at"] = main.CreatedAt.Format(time.RFC3339), main.UpdatedAt.Format(time.RFC3339)
	job := actionsJobFixture(70)
	job["run_id"], job["head_sha"], job["name"], job["status"], job["conclusion"], job["completed_at"] = main.ID, main.HeadSHA, "Requested", "in_progress", nil, nil
	var queried []string
	g := &GitHub{baseURL: "https://api.github.com", httpClient: &http.Client{Transport: ciMainOrderRoundTrip(func(r *http.Request) (*http.Response, error) {
		var payload any
		switch r.URL.Path {
		case actionsRunsPath:
			got := r.URL.Query().Get("check_suite_id")
			queried = append(queried, got)
			if got != strconv.FormatInt(main.CheckSuiteID, 10) {
				t.Fatalf("unexpected attempt read %q", got)
			}
			payload = actionsEnvelope("workflow_runs", []map[string]any{runs}, 1)
		case actionsRunsPath + "/71":
			payload = runs
		case actionsRunsPath + "/71/attempts/1/jobs":
			payload = actionsEnvelope("jobs", []map[string]any{job}, 1)
		default:
			t.Fatalf("unexpected provider path %s", r.URL.Path)
		}
		data, err := json.Marshal(payload)
		if err != nil {
			return nil, err
		}
		return &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: io.NopCloser(bytes.NewReader(data)), Request: r}, nil
	})}}
	target := ciObservationTarget()
	target.HeadSHA = inventory.HeadSHA
	candidate := &CICandidate{State: "complete", Repository: target.Repository, RepositoryID: target.RepositoryID, PullNumber: target.PullNumber, HeadSHA: target.HeadSHA, BaseSHA: target.BaseSHA, BaseRef: target.BaseRef}
	retained := append(make([]ActionsAttempt, 30), newestProof) // one shared slot left
	observation := CIObservation{Candidate: candidate, Actions: &inventory, SelectedCommitSHA: inventory.HeadSHA,
		State: "pending", Assessment: RequiredCIAssessment{State: "pending"}, Attempts: retained}
	var rows []CIMainJobObservation
	_, failures, err := g.collectCIWorkflowAttention(context.Background(), target, observation, map[int64]bool{30: true}, nil, nil,
		func(o CIObservation, attempts []ActionsAttempt) ([]ActionsAttempt, error) {
			var err error
			rows, _, attempts, err = g.collectCurrentCIMainJobs(context.Background(), o, target, []CIMainJobSelector{{WorkflowID: 40, Name: "Requested"}}, attempts)
			return attempts, err
		})
	if !errors.Is(err, ErrCIWorkflowAttemptLimit) || len(failures) != 0 ||
		strings.Join(queried, ",") != strconv.FormatInt(main.CheckSuiteID, 10) ||
		len(rows) != 1 || rows[0].Status != "running" || rows[0].RunID != main.ID {
		t.Fatalf("latest selection did not receive the shared slot before historical fallback: rows=%v failures=%v reads=%v err=%v", rows, failures, queried, err)
	}
}
