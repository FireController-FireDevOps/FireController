package cli

import (
	"context"
	"io"
	"strconv"
	"strings"

	"github.com/FireController-FireDevOps/FireController/internal/client"
)

// statusInvocation covers the read-only answers the website also shows:
//
//	reviews next
//	reviews progress PR [PR...]
//	health stuck
//	health backups
//	health computers
//	jobs changes [--days N]
//	workers inboxes
//	workers wake-location [WORKER_ID]
type statusInvocation struct {
	operation, worker string
	pulls             []int64
	days              int
}

func projectStatusOperation(operation string) bool {
	switch operation {
	case "reviews next", "reviews progress", "health stuck", "health backups", "health computers", "jobs changes", "workers inboxes", "workers wake-location":
		return true
	}
	return false
}

func parseProjectStatus(operation string, args []string) (*statusInvocation, bool) {
	in := &statusInvocation{operation: operation}
	if !projectStatusOperation(operation) {
		return nil, false
	}
	switch operation {
	case "reviews progress":
		for _, arg := range args {
			n, err := strconv.ParseInt(arg, 10, 64)
			if err != nil || strconv.FormatInt(n, 10) != arg {
				return in, false
			}
			in.pulls = append(in.pulls, n)
		}
		return in, client.ValidateReviewProgressPulls(in.pulls) == nil
	case "jobs changes":
		days, ok := parseJobChanges(args)
		in.days = days
		return in, ok
	case "workers wake-location":
		if len(args) == 1 && validResourceID(args[0]) {
			in.worker = args[0]
			return in, true
		}
	}
	return in, len(args) == 0
}

func executeProjectStatus(ctx, parent context.Context, c *client.Client, in *statusInvocation, stdout, stderr io.Writer) int {
	var value any
	var err error
	switch in.operation {
	case "reviews next":
		value, err = c.NextReviews(ctx)
	case "reviews progress":
		value, err = c.ReviewProgress(ctx, in.pulls)
	case "health stuck":
		value, err = c.StuckWork(ctx)
	case "health backups":
		value, err = c.BackupHealth(ctx)
	case "health computers":
		value, err = c.Computers(ctx)
	case "jobs changes":
		value, err = c.JobChanges(ctx, in.days)
	case "workers inboxes":
		value, err = c.WorkerInboxes(ctx)
	case "workers wake-location":
		if in.worker != "" {
			value, err = c.WorkerReach(ctx, in.worker)
		} else {
			value, err = c.WorkerReach(ctx)
		}
	}
	if err != nil {
		return reportClientError(stderr, err, parent)
	}
	return emit(stdout, stderr, value)
}

func parseJobChanges(args []string) (int, bool) {
	if len(args) == 0 {
		return 0, true
	}
	value, assigned := strings.CutPrefix(args[0], "--days=")
	if !assigned {
		if args[0] != "--days" || len(args) != 2 {
			return 0, false
		}
		value = args[1]
	} else if len(args) != 1 {
		return 0, false
	}
	n, err := strconv.Atoi(value)
	return n, err == nil && n >= 1 && n <= 30 && strconv.Itoa(n) == value
}
