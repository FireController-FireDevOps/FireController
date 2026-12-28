package reviewexec

import (
	"context"
	"encoding/json"
	"github.com/FireController-FireDevOps/FireController/internal/cimodel"
	"sort"
	"strings"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/core"
	"github.com/FireController-FireDevOps/FireController/internal/reviewprovider"
)

type ActionsRunDiagnosticRun = cimodel.ActionsRunDiagnosticRun
type ActionsRunDiagnosticJob = cimodel.ActionsRunDiagnosticJob
type ActionsRunDiagnostic = cimodel.ActionsRunDiagnostic
type actionsRunDiagnosticReader interface {
	ObserveActionsRunAttempt(context.Context, string, int64, int64, int64) (reviewprovider.ActionsRunObservation, error)
}

func (e *Engine) ObserveActionsRunDiagnostic(ctx context.Context, scope core.Scope, runID, attempt int64, limit int) (ActionsRunDiagnostic, error) {
	return e.observeActionsRunDiagnostic(ctx, scope, runID, attempt, limit, nil)
}

func (e *Engine) observeActionsRunDiagnostic(ctx context.Context, scope core.Scope, runID, attempt int64, limit int, expected *actionsDiagnosticBinding) (ActionsRunDiagnostic, error) {
	if ctx == nil || e == nil || e.store == nil || runID <= 0 || attempt <= 0 || limit < 1 || limit > 20 {
		return ActionsRunDiagnostic{}, invalid()
	}
	answer, err := e.observeActionsRead(ctx, scope, &actionsDiagnosticRequest{limit: limit, runID: runID, attempt: attempt, expectedBinding: expected})
	return answer.run, err
}
func actionsRunTime(value time.Time) string {
	if value.IsZero() {
		return ""
	}
	return value.UTC().Format(time.RFC3339Nano)
}

func actionsRunJobTimes(status, conclusion string, start, end time.Time) bool {
	return (status != "in_progress" || !start.IsZero()) && ((status == "completed") == !end.IsZero()) && (start.IsZero() || end.IsZero() || !end.Before(start) || status == "completed" && (conclusion == "skipped" || conclusion == "cancelled"))
}
func projectActionsRunDiagnostic(request *actionsDiagnosticRequest, facts reviewprovider.ActionsRunObservation) (ActionsRunDiagnostic, error) {
	b, run := request.binding, facts.Run
	latestObservedTime := facts.ObservedAt.Add(reviewprovider.ActionsDiagnosticClockSkew)
	if run.RepositoryID != b.repositoryID || !strings.EqualFold(run.Repository, b.repository) || run.ID != request.runID || run.RunAttempt != request.attempt || run.ID <= 0 || run.CheckSuiteID <= 0 || run.WorkflowID <= 0 || run.RunNumber <= 0 || !sha.MatchString(run.HeadSHA) || !cimodel.ValidDiagnosticEvent(run.Event) || !cimodel.ValidRunState(run.Status, run.Conclusion) || run.CreatedAt.IsZero() || run.UpdatedAt.Before(run.CreatedAt) || run.UpdatedAt.After(latestObservedTime) || facts.ObservedAt.Before(request.started) || facts.ObservedAt.After(time.Now().Add(5*time.Second)) || facts.ObservedAt.IsZero() || facts.Jobs == nil || len(facts.Jobs) > 800 {
		return ActionsRunDiagnostic{}, actionsDiagnosticUnavailable()
	}
	out := ActionsRunDiagnostic{
		ProjectID: b.project, Repository: b.repository, RepositoryID: b.repositoryID, ObservedAt: actionsRunTime(facts.ObservedAt),
		Run: ActionsRunDiagnosticRun{
			ID: run.ID, CheckSuiteID: run.CheckSuiteID, WorkflowID: run.WorkflowID,
			RunNumber: run.RunNumber, RunAttempt: run.RunAttempt, HeadSHA: run.HeadSHA,
			Event: run.Event, Status: run.Status, Conclusion: run.Conclusion,
			CreatedAt: actionsRunTime(run.CreatedAt), UpdatedAt: actionsRunTime(run.UpdatedAt),
		},
		Limit: request.limit, Total: len(facts.Jobs),
		Capacity: "unknown", Completeness: "non_atomic_attempt_jobs", Jobs: []ActionsRunDiagnosticJob{},
	}
	ids, checks := map[int64]bool{}, map[int64]bool{}
	for _, job := range facts.Jobs {
		label, validLabel := reviewprovider.NormalizeActionsDiagnosticJobLabel(job.Name)
		if job.ID <= 0 || job.CheckRunID <= 0 || ids[job.ID] || checks[job.CheckRunID] || job.HeadSHA != run.HeadSHA || !validLabel || !cimodel.ValidRunState(job.Status, job.Conclusion) || !actionsRunJobTimes(job.Status, job.Conclusion, job.StartedAt, job.CompletedAt) || job.StartedAt.After(latestObservedTime) || job.CompletedAt.After(latestObservedTime) {
			return ActionsRunDiagnostic{}, actionsDiagnosticUnavailable()
		}
		ids[job.ID], checks[job.CheckRunID] = true, true
		switch job.Status {
		case "in_progress":
			out.Running++
		case "completed":
			out.Completed++
		default:
			out.Pending++
		}
		out.Jobs = append(out.Jobs, ActionsRunDiagnosticJob{
			ID: job.ID, CheckRunID: job.CheckRunID, Name: label,
			Status: job.Status, Conclusion: job.Conclusion, StartedAt: actionsRunTime(job.StartedAt),
			CompletedAt: actionsRunTime(job.CompletedAt),
		})
	}
	sort.Slice(out.Jobs, func(i, j int) bool {
		a, b := cimodel.RunPriority(out.Jobs[i].Status, out.Jobs[i].Conclusion), cimodel.RunPriority(out.Jobs[j].Status, out.Jobs[j].Conclusion)
		if a != b {
			return a < b
		}
		return out.Jobs[i].ID < out.Jobs[j].ID
	})
	if len(out.Jobs) > request.limit {
		out.Jobs = out.Jobs[:request.limit]
	}
	for {
		out.Omitted = out.Total - len(out.Jobs)
		raw, err := json.Marshal(out)
		if err != nil {
			return ActionsRunDiagnostic{}, actionsDiagnosticUnavailable()
		}
		if len(raw)+1+len(`,"timed_out":true`) <= actionsDiagnosticBytes {
			return out, nil
		}
		if len(out.Jobs) == 0 {
			return ActionsRunDiagnostic{}, actionsDiagnosticUnavailable()
		}
		out.Jobs = out.Jobs[:len(out.Jobs)-1]
	}
}
