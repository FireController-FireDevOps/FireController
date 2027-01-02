package reviewworkspace

import "testing"

func TestCacheWriterHoldClearsOnlyOnMatchingPositiveCompletion(t *testing.T) {
	for _, completion := range []cacheWriterCompletion{cacheWriterConfirmedAbsent, cacheWriterConfirmedNotStarted} {
		hold, begun := beginCacheWriter(nil, "cache-1", "attempt-1")
		if !begun || cacheWriterMayReuse(hold) {
			t.Fatal("new writer did not hold cache")
		}
		remaining, cleared := settleCacheWriter(hold, "cache-1", "attempt-1", completion)
		if !cleared || !cacheWriterMayReuse(remaining) {
			t.Fatal("matching positive completion did not clear hold")
		}
	}
}

func TestCacheWriterHoldSurvivesUnknownCompletionAndRestart(t *testing.T) {
	hold, begun := beginCacheWriter(nil, "cache-1", "attempt-1")
	if !begun {
		t.Fatal("new writer was not recorded")
	}
	// Copy the retained data into a new value, without any process-local
	// completion state. Restart itself does not establish absence.
	restarted := *hold
	remaining, cleared := settleCacheWriter(&restarted, "cache-1", "attempt-1", cacheWriterUnknown)
	if cleared || remaining != &restarted || cacheWriterMayReuse(remaining) {
		t.Fatal("unknown completion cleared the retained hold")
	}
	next, begun := beginCacheWriter(remaining, "cache-1", "attempt-2")
	if begun || next != remaining {
		t.Fatal("retained unresolved writer allowed reuse")
	}
	for _, mismatch := range []struct{ cacheKey, attemptID string }{
		{"cache-2", "attempt-1"}, {"cache-1", "attempt-2"},
	} {
		if got, cleared := settleCacheWriter(remaining, mismatch.cacheKey, mismatch.attemptID, cacheWriterConfirmedAbsent); cleared || got != remaining {
			t.Fatal("completion for another writer cleared the hold")
		}
	}
	unsupported := restarted
	unsupported.Version++
	if got, cleared := settleCacheWriter(&unsupported, "cache-1", "attempt-1", cacheWriterConfirmedAbsent); cleared || got != &unsupported {
		t.Fatal("unrecognized retained record was cleared")
	}
}

func TestCacheWriterHoldRejectsIncompleteIdentityAndUnknownOutcome(t *testing.T) {
	if _, begun := beginCacheWriter(nil, "", "attempt-1"); begun {
		t.Fatal("missing cache identity accepted")
	}
	if _, begun := beginCacheWriter(nil, "cache-1", ""); begun {
		t.Fatal("missing attempt identity accepted")
	}
	hold, _ := beginCacheWriter(nil, "cache-1", "attempt-1")
	for _, completion := range []cacheWriterCompletion{cacheWriterUnknown, cacheWriterCompletion(99)} {
		if got, cleared := settleCacheWriter(hold, "cache-1", "attempt-1", completion); cleared || got != hold {
			t.Fatal("unknown evidence cleared the hold")
		}
	}
}
