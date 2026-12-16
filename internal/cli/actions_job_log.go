package cli

import (
	"strconv"
	"strings"

	"github.com/FireController-FireDevOps/FireController/internal/client"
)

func parseActionsJobLog(args []string) (*client.ActionsJobLogOptions, bool) {
	input := &client.ActionsJobLogOptions{}
	seen := map[string]bool{}
	for i := 0; i < len(args); i++ {
		key, raw, hasValue := strings.Cut(args[i], "=")
		if (key != "--job" && key != "--offset" && key != "--scan-from") || seen[key] {
			return nil, false
		}
		seen[key] = true
		if !hasValue {
			i++
			if i >= len(args) {
				return nil, false
			}
			raw = args[i]
		}
		value, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || value < 0 || strconv.FormatInt(value, 10) != raw {
			return nil, false
		}
		switch key {
		case "--job":
			input.JobID = value
		case "--offset":
			input.Offset = &value
		case "--scan-from":
			input.ScanFrom = &value
		}
	}
	return input, client.ValidateActionsJobLogOptions(*input) == nil
}
