package reviewworkspace

// A cacheWriterHold is a retained claim that a particular writer may have
// started. It is not evidence that a process has stopped and is not a
// permission to remove artifacts. Persistence and writer supervision belong
// to the caller; these transitions do not perform any I/O.
type cacheWriterHold struct {
	Version   int
	CacheKey  string
	AttemptID string
}

const cacheWriterHoldVersion = 1

type cacheWriterCompletion uint8

const (
	cacheWriterUnknown cacheWriterCompletion = iota
	cacheWriterConfirmedAbsent
	cacheWriterConfirmedNotStarted
)

// An existing record blocks reuse, even when its version or identity is
// unrecognized. A new record must be durably retained before starting work.
func beginCacheWriter(previous *cacheWriterHold, cacheKey, attemptID string) (*cacheWriterHold, bool) {
	if previous != nil || cacheKey == "" || attemptID == "" {
		return previous, false
	}
	return &cacheWriterHold{Version: cacheWriterHoldVersion, CacheKey: cacheKey, AttemptID: attemptID}, true
}

func cacheWriterMayReuse(hold *cacheWriterHold) bool {
	return hold == nil
}

// Only matching positive lifecycle evidence permits removal of the retained
// hold. Unknown, mismatched or unsupported evidence leaves it unchanged.
func settleCacheWriter(hold *cacheWriterHold, cacheKey, attemptID string, completion cacheWriterCompletion) (*cacheWriterHold, bool) {
	if hold == nil || hold.Version != cacheWriterHoldVersion || cacheKey == "" || attemptID == "" ||
		hold.CacheKey != cacheKey || hold.AttemptID != attemptID {
		return hold, false
	}
	switch completion {
	case cacheWriterConfirmedAbsent, cacheWriterConfirmedNotStarted:
		return nil, true
	default:
		return hold, false
	}
}
