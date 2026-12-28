package cli

import (
	"strconv"
	"strings"

	"github.com/FireController-FireDevOps/FireController/internal/client"
)

func parseFleetWakeReport(args []string) (client.FleetWakeReportOptions, bool) {
	var options client.FleetWakeReportOptions
	seen := map[string]bool{}
	for i := 0; i < len(args); i++ {
		flag, raw, assigned := strings.Cut(args[i], "=")
		if flag != "--hours" && flag != "--limit" && flag != "--worker" || seen[flag] {
			return options, false
		}
		seen[flag] = true
		if !assigned {
			i++
			if i >= len(args) {
				return options, false
			}
			raw = args[i]
		}
		if raw == "" {
			return options, false
		}
		if flag == "--worker" {
			options.WorkerID = raw
			continue
		}
		value, err := strconv.Atoi(raw)
		if err != nil || strconv.Itoa(value) != raw || value < 1 {
			return options, false
		}
		if flag == "--hours" {
			options.Hours = value
		} else {
			options.Limit = value
		}
	}
	return options, client.ValidateFleetWakeReportOptions(options) == nil
}
