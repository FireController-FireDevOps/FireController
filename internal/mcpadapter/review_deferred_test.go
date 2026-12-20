package mcpadapter

import (
	"strings"
	"testing"
)

func TestDeferredFindingsToolParsesExplicitReadBounds(t *testing.T) {
	a, err := reviewDeferredArguments([]byte(`{"pull_number":42,"limit":2,"cursor":"next-page"}`))
	if err != nil || a.reviewDeferred.PullNumber != 42 || a.reviewDeferred.Limit != 2 || a.reviewDeferred.Cursor != "next-page" {
		t.Fatal(a, err)
	}
	for _, input := range []string{
		`{"pull_number":42,"pull_number":43}`, `{"pull_number":2147483648}`, `{"limit":101}`, `{"action":"write"}`,
		`{"pull_number":null}`, `{"pull_number":0}`, `{"pull_number":-1}`, `{"pull_number":"1"}`,
		`{"limit":null}`, `{"limit":0}`, `{"limit":-1}`, `{"limit":"1"}`,
		`{"pull_number":42.01}`, `{"limit":1e-1}`, `{"limit":101.0}`, `{"pull_number":2147483648.0}`,
		`{"limit":0e100}`, `{"pull_number":-0.0}`, `{"pull_number":1e2048}`, `{"limit":1e500000000}`,
		`{"limit":2.0,"limit":3e0}`, `{"unknown":42.0}`, `{"Limit":3.0}`, `null`,
		`{"cursor":null}`, `{"cursor":""}`, `{"cursor":1}`, `{"cursor":"` + strings.Repeat("x", 4097) + `"}`,
	} {
		if _, err := reviewDeferredArguments([]byte(input)); err == nil {
			t.Errorf("accepted invalid input %.100q", input)
		}
	}
}

func TestDeferredFindingsToolPreservesOmissionAndInclusiveBounds(t *testing.T) {
	for _, input := range []string{"", "{}"} {
		a, err := reviewDeferredArguments([]byte(input))
		if err != nil || a.reviewDeferred.PullNumber != 0 || a.reviewDeferred.Limit != 0 || a.reviewDeferred.Cursor != "" {
			t.Fatalf("omitted fields: %v, %v", a, err)
		}
	}
	a, err := reviewDeferredArguments([]byte(`{"pull_number":1,"limit":1,"cursor":"x"}`))
	if err != nil || a.reviewDeferred.PullNumber != 1 || a.reviewDeferred.Limit != 1 || a.reviewDeferred.Cursor != "x" {
		t.Fatalf("minimum: %v, %v", a, err)
	}
	a, err = reviewDeferredArguments([]byte(`{"pull_number":2147483647,"limit":100,"cursor":"` + strings.Repeat("x", 4096) + `"}`))
	if err != nil || a.reviewDeferred.PullNumber != 2147483647 || a.reviewDeferred.Limit != 100 || len(a.reviewDeferred.Cursor) != 4096 {
		t.Fatalf("maximum: %v, %v", a, err)
	}
}

func TestDeferredFindingsToolAcceptsExactJSONSchemaIntegers(t *testing.T) {
	for _, input := range []string{
		`{"pull_number":42.0,"limit":1e2,"cursor":"next-page"}`,
		`{"pull_number":420e-1,"limit":100.000,"cursor":"next-page"}`,
	} {
		got, err := reviewDeferredArguments([]byte(input))
		if err != nil || got.reviewDeferred.PullNumber != 42 || got.reviewDeferred.Limit != 100 || got.reviewDeferred.Cursor != "next-page" {
			t.Fatalf("exact integers and cursor: %+v, %v", got, err)
		}
	}
}
