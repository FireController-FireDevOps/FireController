package apicontract

import (
	"encoding/json"
	"os"
	"testing"
)

type examples[T any] struct {
	Valid   []T `json:"valid"`
	Invalid []T `json:"invalid"`
}

func TestSharedContract(t *testing.T) {
	raw, err := os.ReadFile("../../webapp/src/api-contract.json")
	if err != nil {
		t.Fatal(err)
	}
	var contract struct {
		Timestamp  examples[string]  `json:"timestamp"`
		PullNumber examples[float64] `json:"pull_number"`
	}
	if err := json.Unmarshal(raw, &contract); err != nil {
		t.Fatal(err)
	}
	check(t, "timestamp", Timestamp, contract.Timestamp)
	check(t, "pull_number", PullNumber, contract.PullNumber)
}

func check[T any](t *testing.T, name string, rule func(T) bool, cases examples[T]) {
	t.Helper()
	if len(cases.Valid) == 0 || len(cases.Invalid) == 0 {
		t.Fatalf("%s: contract needs valid and invalid examples", name)
	}
	for _, value := range cases.Valid {
		if !rule(value) {
			t.Errorf("%s: %v should be valid", name, value)
		}
	}
	for _, value := range cases.Invalid {
		if rule(value) {
			t.Errorf("%s: %v should be invalid", name, value)
		}
	}
}
