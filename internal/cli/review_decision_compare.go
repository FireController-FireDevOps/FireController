package cli

import (
	"context"
	"math"
	"strconv"

	"github.com/FireController-FireDevOps/FireController/internal/client"
)

type reviewDecisionCompareArguments struct {
	Channel string
	Pull    int64
	Older   int64
	Newer   int64
	Limit   int
}

func parseReviewDecisionCompare(args []string) (reviewDecisionCompareArguments, bool) {
	out := reviewDecisionCompareArguments{Limit: 50}
	if len(args)%2 != 0 {
		return out, false
	}
	seen := map[string]bool{}
	for i := 0; i < len(args); i += 2 {
		flag, raw := args[i], args[i+1]
		if seen[flag] {
			return out, false
		}
		seen[flag] = true
		if flag == "--channel" {
			out.Channel = raw
			continue
		}
		value, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || value < 1 || strconv.FormatInt(value, 10) != raw {
			return out, false
		}
		switch flag {
		case "--pr":
			out.Pull = value
		case "--older-sequence":
			out.Older = value
		case "--newer-sequence":
			out.Newer = value
		case "--limit":
			if value > 100 {
				return out, false
			}
			out.Limit = int(value)
		default:
			return out, false
		}
	}
	return out, (out.Channel == "cli" || out.Channel == "hosted") &&
		out.Pull > 0 && out.Pull <= math.MaxInt32 && out.Older > 0 && out.Older < out.Newer
}

func (args reviewDecisionCompareArguments) historyBefore() int64 {
	if args.Newer == math.MaxInt64 {
		return 0
	}
	return args.Newer + 1
}

func executeReviewDecisionCompare(ctx context.Context, service *client.Client, args reviewDecisionCompareArguments) (any, error) {
	page, err := service.ReviewSelectionDecisionHistory(ctx, args.Channel, args.historyBefore(), args.Limit)
	if err != nil {
		return nil, err
	}
	return page.ComparePull(args.Pull, args.Older, args.Newer)
}
