package reviewexec

import (
	"context"
	"encoding/json"
	"github.com/FireController-FireDevOps/FireController/internal/cimodel"
	"slices"
	"strings"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/core"
	"github.com/FireController-FireDevOps/FireController/internal/reviewprovider"
)

// ActionsJobLogBytes bounds one job-log answer, well under MCP transport limits.
const ActionsJobLogBytes = 96 << 10

type ActionsJobLogText = cimodel.ActionsJobLogText
type ActionsJobLog = cimodel.ActionsJobLog
type actionsJobLogReader interface {
	ReadActionsJobLog(context.Context, string, int64, int64, int64, int64) (reviewprovider.ActionsJobLog, error)
}

// ObserveActionsJobLog reads one job log of the bound repository through the
// shared one-shot diagnostic permit. offset -1 selects failure excerpts, from
// scanFrom when resuming a cut scan (-1 reads the end first).
func (e *Engine) ObserveActionsJobLog(ctx context.Context, scope core.Scope, jobID, offset, scanFrom int64) (ActionsJobLog, error) {
	if ctx == nil || e == nil || e.store == nil || jobID <= 0 || offset < -1 || scanFrom < -1 || offset >= 0 && scanFrom >= 0 {
		return ActionsJobLog{}, invalid()
	}
	answer, err := e.observeActionsRead(ctx, scope, &actionsDiagnosticRequest{jobID: jobID, offset: offset, scanFrom: scanFrom})
	return answer.log, err
}

func joinJobLog(lines []reviewprovider.ActionsJobLogLine) *ActionsJobLogText {
	if len(lines) == 0 {
		return nil
	}
	text := make([]string, len(lines))
	for i, line := range lines {
		text[i] = line.Text
	}
	return &ActionsJobLogText{Offset: lines[0].Offset, Text: strings.Join(text, "\n")}
}

func projectActionsJobLog(request *actionsDiagnosticRequest, facts reviewprovider.ActionsJobLog) (ActionsJobLog, error) {
	b := request.binding
	if facts.JobID != request.jobID || facts.TotalBytes < -1 {
		return ActionsJobLog{}, actionsDiagnosticUnavailable()
	}
	out := ActionsJobLog{ProjectID: b.project, Repository: b.repository, RepositoryID: b.repositoryID, ObservedAt: time.Now().UTC().Format(time.RFC3339Nano), JobID: facts.JobID, ScannedLines: facts.TotalLines, Truncated: facts.Truncated, MoreFailures: facts.MoreMarks, ScannedBytes: facts.ScannedBytes}
	if facts.StorageTotalBytes != nil {
		out.TotalBytes = facts.StorageTotalBytes
	} else if facts.TotalBytes >= 0 && !facts.TotalBytesUnknown {
		out.TotalBytes = &facts.TotalBytes
	}
	if out.TotalBytes != nil && !facts.Truncated && facts.ResumeOffset < 0 && facts.NextOffset < 0 && facts.ScannedBytes == *out.TotalBytes {
		out.TotalLines = &facts.TotalLines
	}
	if facts.ResumeOffset >= 0 && request.offset < 0 {
		resume := facts.ResumeOffset
		out.ResumeOffset = &resume
	}
	if request.offset >= 0 {
		out.ScannedLines = int64(len(facts.Page))
		out.ScannedBytes = 0
		if len(facts.Page) > 0 {
			if facts.PageSkippedBytes < 0 || facts.PageSkippedBytes > facts.ScannedBytes {
				return ActionsJobLog{}, actionsDiagnosticUnavailable()
			}
			out.ScannedBytes = facts.ScannedBytes - facts.PageSkippedBytes
			if facts.NextOffset >= 0 {
				out.ScannedBytes = facts.NextOffset - facts.Page[0].Offset
				if out.ScannedBytes <= 0 {
					return ActionsJobLog{}, actionsDiagnosticUnavailable()
				}
			}
		}
		return fitActionsJobLogPage(out, facts.Page, request.offset, facts.NextOffset)
	}
	out.FailureLines = &facts.Failures
	for _, window := range facts.Excerpts {
		text := joinJobLog(window)
		if text == nil {
			return ActionsJobLog{}, actionsDiagnosticUnavailable()
		}
		out.Excerpts = append(out.Excerpts, *text)
	}
	out.Tail = joinJobLog(facts.Tail)

	// Trim the earliest excerpts first: the latest failures and the tail are
	// usually the cause. Their offsets stay listed for paging.
	for {
		raw, err := json.Marshal(out)
		if err != nil {
			return ActionsJobLog{}, actionsDiagnosticUnavailable()
		}
		if len(raw)+1 <= ActionsJobLogBytes {
			return out, nil
		}
		if len(out.Excerpts) == 0 {
			return ActionsJobLog{}, actionsDiagnosticUnavailable()
		}
		out.MoreFailures = append(slices.Clone(out.MoreFailures), reviewprovider.FirstJobLogFailure(facts.Excerpts[out.OmittedText]))
		slices.Sort(out.MoreFailures)
		out.Excerpts, out.OmittedText = out.Excerpts[1:], out.OmittedText+1
	}
}

// Fit the encoded page, not just its displayed text. Budget for the real
// encoder (including HTML escaping) and the line-offset continuation, plus
// the newline used by WriteJSON. Keep the provider cursor if all lines fit.
func fitActionsJobLogPage(out ActionsJobLog, lines []reviewprovider.ActionsJobLogLine, requested, providerNext int64) (ActionsJobLog, error) {
	candidate := func(n int) ActionsJobLog {
		page := out
		page.Page = joinJobLog(lines[:n])
		if page.Page == nil {
			page.Page = &ActionsJobLogText{Offset: requested}
		}
		next := providerNext
		if n < len(lines) {
			next = lines[n].Offset
			page.ScannedLines = int64(n)
			page.ScannedBytes = next - page.Page.Offset
		}
		if next >= 0 {
			page.NextOffset = &next
		}
		return page
	}
	fits := func(page ActionsJobLog) bool {
		raw, err := json.Marshal(page)
		return err == nil && len(raw)+1 <= ActionsJobLogBytes
	}
	if page := candidate(len(lines)); fits(page) {
		return page, nil
	}
	// The full page may omit NextOffset, so test it above. All shortened
	// candidates include it and grow monotonically as lines are added.
	best := 0
	for lo, hi := 1, len(lines)-1; lo <= hi; {
		mid := lo + (hi-lo)/2
		if fits(candidate(mid)) {
			best = mid
			lo = mid + 1
		} else {
			hi = mid - 1
		}
	}
	if best == 0 || lines[best].Offset <= requested {
		return ActionsJobLog{}, actionsDiagnosticUnavailable()
	}
	return candidate(best), nil
}
