package reviewworkspace

import "testing"

func TestCacheWriterCompletionUsesOnlyPositiveLifecycleEvidence(t *testing.T) {
	for _, tc := range []struct {
		name           string
		runReturned    bool
		processStarted bool
		observedAbsent bool
		want           cacheWriterCompletion
	}{
		{"not returned", false, false, false, cacheWriterUnknown},
		{"explicit no-start", true, false, false, cacheWriterConfirmedNotStarted},
		{"returned without group observation", true, true, false, cacheWriterUnknown},
		{"confirmed group absence", true, true, true, cacheWriterConfirmedAbsent},
	} {
		t.Run(tc.name, func(t *testing.T) {
			receipt := fetchProcessReceipt{absent: tc.observedAbsent, writerCompletion: cacheWriterConfirmedAbsent}
			recordCacheWriterCompletion(&receipt, tc.runReturned, tc.processStarted)
			if receipt.writerCompletion != tc.want || receipt.absent != tc.observedAbsent {
				t.Fatalf("unexpected receipt: %+v", receipt)
			}
		})
	}
	recordCacheWriterCompletion(nil, false, false)
}

func TestCacheWriterSuccessRequiresExplicitGroupObservation(t *testing.T) {
	for _, tc := range []struct {
		name           string
		runReturned    bool
		processStarted bool
		failed         bool
		confirmed      bool
		wantCalls      int
		want           cacheWriterCompletion
	}{
		{"confirmed success", true, true, false, true, 1, cacheWriterConfirmedAbsent},
		{"unconfirmed success", true, true, false, false, 1, cacheWriterUnknown},
		{"failure already handled", true, true, true, false, 0, cacheWriterUnknown},
		{"explicit no-start", true, false, true, false, 0, cacheWriterConfirmedNotStarted},
		{"not returned", false, false, false, false, 0, cacheWriterUnknown},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var receipt fetchProcessReceipt
			recordCacheWriterCompletion(&receipt, tc.runReturned, tc.processStarted)
			calls := 0
			qualifySuccessfulCacheWriter(&receipt, tc.runReturned, tc.processStarted, tc.failed, func() bool {
				calls++
				return tc.confirmed
			})
			if calls != tc.wantCalls || receipt.writerCompletion != tc.want || receipt.absent {
				t.Fatalf("unexpected writer receipt: %+v, observations: %d", receipt, calls)
			}
		})
	}
	qualifySuccessfulCacheWriter(nil, true, true, false, func() bool {
		t.Fatal("no receipt requested")
		return false
	})
}
