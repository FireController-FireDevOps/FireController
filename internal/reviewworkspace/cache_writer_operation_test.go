package reviewworkspace

import (
	"errors"
	"slices"
	"testing"
)

func TestIsCacheWriterUnprovenDiagnostic(t *testing.T) {
	ordinary := errors.New("ordinary command result")
	for _, tc := range []struct {
		err  error
		want bool
	}{
		{nil, false},
		{ordinary, false},
		{errCacheWriterUnproven, true},
		{errors.Join(errCacheWriterUnproven, ordinary), true},
		{errors.New(errCacheWriterUnproven.Error()), false},
	} {
		if got := IsCacheWriterUnproven(tc.err); got != tc.want {
			t.Fatalf("cache diagnostic = %v, want %v", got, tc.want)
		}
	}
}

func TestRetainedCacheWriterRequiresDurableBeginAndPositiveSettlement(t *testing.T) {
	ordinary := errors.New("ordinary command result")
	metadata := errors.New("metadata unavailable")
	for _, tc := range []struct {
		name       string
		beginErr   error
		workErr    error
		completion cacheWriterCompletion
		settleErr  error
		want       error
		steps      []string
	}{
		{"begin unavailable", metadata, nil, cacheWriterUnknown, nil, errCacheWriterUnproven, []string{"begin"}},
		{"unknown completion", nil, ordinary, cacheWriterUnknown, nil, errCacheWriterUnproven, []string{"begin", "work"}},
		{"positive completion", nil, nil, cacheWriterConfirmedAbsent, nil, nil, []string{"begin", "work", "settle"}},
		{"positive no-start", nil, ordinary, cacheWriterConfirmedNotStarted, nil, ordinary, []string{"begin", "work", "settle"}},
		{"settlement unavailable", nil, nil, cacheWriterConfirmedAbsent, metadata, errCacheWriterUnproven, []string{"begin", "work", "settle"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var steps []string
			_, err, _ := withRetainedCacheWriter(
				func() error {
					steps = append(steps, "begin")
					return tc.beginErr
				},
				func(completion cacheWriterCompletion) error {
					steps = append(steps, "settle")
					if completion != tc.completion {
						t.Fatalf("unexpected completion: %v", completion)
					}
					return tc.settleErr
				},
				func() (string, error, fetchProcessReceipt) {
					steps = append(steps, "work")
					return "", tc.workErr, fetchProcessReceipt{writerCompletion: tc.completion}
				},
			)
			if !errors.Is(err, tc.want) || !slices.Equal(steps, tc.steps) {
				t.Fatalf("unexpected result: %v, steps: %v", err, steps)
			}
		})
	}
}
