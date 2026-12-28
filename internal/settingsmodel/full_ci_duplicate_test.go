package settingsmodel

import (
	"encoding/json"
	"reflect"
	"testing"
)

func TestFullCISetsRequireCaseDistinctNames(t *testing.T) {
	more, _ := Lookup(FullCIMore)
	for _, tc := range []struct {
		name          string
		label, status string
	}{
		{"label", "RUN-CI", "Build"},
		{"status", "run-build", "ci"},
		{"unicode label", "Run-K", "Build"},
		{"unicode status", "run-build", "ς"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			first := FullCISet{Workflow: "ci.yml", Label: "run-ci", Status: "CI"}
			if tc.name == "unicode label" {
				first.Label = "run-k"
			}
			if tc.name == "unicode status" {
				first.Status = "Σ"
			}
			second := FullCISet{Workflow: "build.yml", Label: tc.label, Status: tc.status}
			for _, sets := range [][]FullCISet{{first, second}, {second, first}} {
				value, err := json.Marshal(sets)
				if err != nil {
					t.Fatal(err)
				}
				if _, err := ParseFullCISets(string(value)); err == nil || more.ValidValue(string(value)) {
					t.Error("accepted case-equivalent additional full-CI names")
				}
			}
		})
	}
	want := []FullCISet{
		{Workflow: "ci.yml", Label: "Run-CI", Status: "Full CI / Build"},
		{Workflow: "smoke.yml", Label: "RUN-Smoke", Status: "Full CI / Café"},
	}
	value, err := json.Marshal(want)
	if err != nil {
		t.Fatal(err)
	}
	got, err := ParseFullCISets(string(value))
	if err != nil || !more.ValidValue(string(value)) || !reflect.DeepEqual(got, want) {
		t.Fatal("distinct names or original spelling lost", got, err)
	}
}
