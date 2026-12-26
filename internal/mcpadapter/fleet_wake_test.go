package mcpadapter

import (
	"encoding/json"
	"strings"
	"testing"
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
	for _, id := range []string{strings.Repeat("w", 129), strings.Repeat("w", 300)} {
		raw, _ := json.Marshal(map[string]string{"worker_id": id})
		if args, err := parseArguments("fleet_wake_report", raw); err != nil || args.fleetWakeReport.WorkerID != id {
			t.Fatal("retained worker selector rejected", err)
		}
	}
	definition := fleetWakeReportDefinition()
	if definition.name != "fleet_wake_report" || definition.schema["additionalProperties"] != false {
		t.Fatal("wake report discovery changed", definition)
	}
}
