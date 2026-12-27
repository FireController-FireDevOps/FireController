package mcpadapter

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/FireController-FireDevOps/FireController/internal/workermodel"
)

func TestFleetWakeReportMCPStrictReadArguments(t *testing.T) {
	for _, raw := range []string{`{}`, `{"hours":1,"limit":1}`, `{"hours":168,"limit":100,"worker_id":"worker-one"}`} {
		if _, err := parseArguments("fleet_wake_report", json.RawMessage(raw)); err != nil {
			t.Fatal(raw, err)
		}
	}
	for _, raw := range []string{`null`, `[]`, `{"limit":null}`, `{"limit":0}`, `{"limit":101}`, `{"hours":0}`, `{"hours":169}`, `{"hours":1.5}`, `{"limit":1,"limit":2}`, `{"worker_id":null}`, `{"worker_id":""}`, `{"worker_id":"../foreign"}`, `{"settings":true}`, `{"Limit":1}`, `{"limit":"1"}`, `{"idempotency_key":"forbidden"}`} {
		if _, err := parseArguments("fleet_wake_report", json.RawMessage(raw)); err == nil {
			t.Fatal("unsafe selector accepted", raw)
		}
	}
	for _, id := range []string{strings.Repeat("w", 129), strings.Repeat("w", 300), strings.Repeat("w", workermodel.FleetWakeWorkerIDBytes), strings.Repeat("<", workermodel.FleetWakeWorkerIDBytes)} {
		raw, _ := json.Marshal(map[string]string{"worker_id": id})
		if args, err := parseArguments("fleet_wake_report", raw); err != nil || args.fleetWakeReport.WorkerID != id {
			t.Fatal("retained worker selector rejected", err)
		}
	}
	// The largest legal selector may be encoded using six-byte escapes for
	// every byte; full option keys and other options must fit too.
	want := strings.Repeat("w", workermodel.FleetWakeWorkerIDBytes)
	escaped := json.RawMessage(`{"hours":168,"limit":100,"worker_id":"` + strings.Repeat(`\u0077`, workermodel.FleetWakeWorkerIDBytes) + `"}`)
	if args, err := parseArguments("fleet_wake_report", escaped); err != nil || args.fleetWakeReport.WorkerID != want || args.fleetWakeReport.Hours != 168 || args.fleetWakeReport.Limit != 100 {
		t.Fatal("encoded full-bound selector rejected", err)
	}
	for _, raw := range []json.RawMessage{
		json.RawMessage(`{"worker_id":"` + strings.Repeat("w", workermodel.FleetWakeWorkerIDBytes+1) + `"}`),
		json.RawMessage(strings.Repeat(" ", 32<<10) + `{}`),
	} {
		if _, err := parseArguments("fleet_wake_report", raw); err == nil {
			t.Fatal("oversized selector or envelope accepted")
		}
	}
	definition := fleetWakeReportDefinition()
	if definition.name != "fleet_wake_report" || definition.schema["additionalProperties"] != false {
		t.Fatal("wake report discovery changed", definition)
	}
}
