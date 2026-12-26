package reviewprovider

import (
	"context"
	"errors"
	"net/http"
	"regexp"
	"strconv"
	"strings"
)

// ErrNoFullCIRun means no run for this comparison could be tied to the
// pending status. Retrying a metadata-only run would leave it pending.
var ErrNoFullCIRun = errors.New("no matching full CI run")

// RerunFullCI selects the workflow run that reported the pending status.
// A later pull_request event can be just a title edit and skip all tests.
func (g *GitHub) RerunFullCI(ctx context.Context, repository, workflow string, number int64, head string, status CommitStatus) (bool, error) {
	if status.State != "pending" || !validPullCI(repository, workflow, number, head) {
		return false, invalidSelector()
	}
	run, err := g.pendingStatusRun(ctx, repository, workflow, head, status)
	if err != nil {
		return false, err
	}
	if run.ID <= 0 {
		return false, ErrNoFullCIRun
	}
	// Read the live comparison last. GitHub reruns the original merge,
	// even when the PR has since moved to another parent.
	pull, err := g.Pull(ctx, repository, number)
	if err != nil {
		return false, err
	}
	if pull.State != "open" || pull.HeadSHA != head || !run.matches(number, head, pull.BaseSHA, pull.BaseRef) {
		return false, ErrNoFullCIRun
	}
	// Some workflows also record the event's base in their run name.
	// It can disprove a match even if the PR association looks current.
	for field := range strings.FieldsSeq(run.DisplayTitle) {
		if base, ok := strings.CutPrefix(field, "base-"); ok && lowerCISHA(base) && base != pull.BaseSHA {
			return false, ErrNoFullCIRun
		}
	}
	return g.rerunPullRun(ctx, repository, run)
}

var fullCIRunLink = regexp.MustCompile(`^https://github\.com/([^/]+/[^/]+)/actions/runs/([1-9][0-9]{0,18})(?:/attempts/([1-9][0-9]{0,18}))?$`)

// Read a linked run directly, even if later edits pushed it off the list.
// Never follow the supplied URL. GitHub reruns by ID, so a link to an
// earlier attempt cannot authorize another attempt.
func (g *GitHub) pendingStatusRun(ctx context.Context, repository, workflow, head string, status CommitStatus) (pullCIRun, error) {
	if status.TargetURL == nil || *status.TargetURL == "" {
		page, err := g.pullCIRuns(ctx, repository, workflow, head)
		if err != nil {
			return pullCIRun{}, err
		}
		return page.runAt(status.CreatedAt), nil
	}
	link := fullCIRunLink.FindStringSubmatch(*status.TargetURL)
	if link == nil || !strings.EqualFold(link[1], repository) {
		return pullCIRun{}, ErrNoFullCIRun
	}
	var run pullCIRun
	err := g.requestJSON(ctx, http.MethodGet, "/repos/"+repository+"/actions/runs/"+link[2], nil, nil, http.StatusOK, &run)
	if err != nil {
		var providerErr *Error
		if errors.As(err, &providerErr) && providerErr.Code == "provider_not_found" {
			return pullCIRun{}, ErrNoFullCIRun
		}
		return pullCIRun{}, err
	}
	if strconv.FormatInt(run.ID, 10) != link[2] || run.Path != workflowDirectory+workflow ||
		link[3] != "" && strconv.FormatInt(run.RunAttempt, 10) != link[3] {
		return pullCIRun{}, ErrNoFullCIRun
	}
	return run, nil
}

// Without a link the configured workflow must itself have posted pending.
// Only use its timestamp when one run could have posted it. A rerun can
// extend an older run's interval across a newer edit, making both ambiguous.
func (page pullCIRunPage) runAt(timestamp string) pullCIRun {
	at, err := parseTimestamp(timestamp)
	if err != nil || page.Total != len(page.Runs) {
		return pullCIRun{}
	}
	var match pullCIRun
	for _, run := range page.Runs {
		start, startErr := parseTimestamp(run.CreatedAt)
		end, endErr := parseTimestamp(run.UpdatedAt)
		if startErr != nil || endErr != nil || end.Before(start) {
			return pullCIRun{}
		}
		if !at.Before(start) && !at.After(end) {
			if match.ID != 0 || run.ID <= 0 {
				return pullCIRun{}
			}
			match = run
		}
	}
	return match
}
