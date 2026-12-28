package mcpadapter

import (
	"bytes"
	"encoding/json"

	"github.com/FireController-FireDevOps/FireController/internal/client"
	"github.com/FireController-FireDevOps/FireController/internal/strictjson"
	"github.com/FireController-FireDevOps/FireController/internal/workermodel"
)

func fleetWakeReportArguments(raw json.RawMessage) (arguments, error) {
	var args arguments
	if len(raw) == 0 {
		raw = []byte("{}")
	}
	// A retained selector can occupy its full byte bound even when JSON
	// encodes every ASCII byte as a six-byte Unicode escape. Leave room for
	// the envelope and other selectors; the decoded ID limit is unchanged.
	const maxFleetWakeReportArguments = 6*workermodel.FleetWakeWorkerIDBytes + 1024
	if len(raw) > maxFleetWakeReportArguments || strictjson.Decode(raw, &args.fleetWakeReport) != nil {
		return args, invalidArguments()
	}
	var fields map[string]json.RawMessage
	if json.Unmarshal(raw, &fields) != nil || fields == nil {
		return args, invalidArguments()
	}
	for key, value := range fields {
		if bytes.Equal(bytes.TrimSpace(value), []byte("null")) || key == "hours" && args.fleetWakeReport.Hours == 0 || key == "limit" && args.fleetWakeReport.Limit == 0 || key == "worker_id" && args.fleetWakeReport.WorkerID == "" {
			return args, invalidArguments()
		}
	}
	if client.ValidateFleetWakeReportOptions(args.fleetWakeReport) != nil {
		return args, invalidArguments()
	}
	return args, nil
}

func fleetWakeReportDefinition() definition {
	return definition{"fleet_wake_report", "Read a fleet wake report scoped to the bound project, noisiest first, optionally selecting one worker. Requires project read access. Project readers see job-ready and worker-state summaries only; full peer attention and wake destination detail remains project-manager-only. Uses retained evidence only, with configured sources, attention causes and related work separate from attempted or delivered wakes; unknown timing and missing delivery evidence stay explicit. hours defaults to 24 (1–168); limit defaults to 50 (1–100), with omitted rows reported. No GUI, provider calls, scheduling changes or writes. See docs/worker-wake.md.", map[string]any{"type": "object", "additionalProperties": false, "properties": map[string]any{
		"hours":     map[string]any{"type": "integer", "minimum": 1, "maximum": 168},
		"limit":     map[string]any{"type": "integer", "minimum": 1, "maximum": 100},
		"worker_id": map[string]any{"type": "string", "minLength": 1, "maxLength": workermodel.FleetWakeWorkerIDBytes},
	}}}
}
