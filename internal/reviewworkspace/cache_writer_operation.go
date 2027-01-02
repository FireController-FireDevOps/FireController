package reviewworkspace

import (
	"crypto/rand"
	"errors"
)

// The retained hold is not an operational error that can be ignored just
// because the command was a best-effort pin update.
var errCacheWriterUnproven = errors.New("review cache writer custody is unproven")

// IsCacheWriterUnproven classifies the existing hold for operator diagnostics only.
func IsCacheWriterUnproven(err error) bool {
	return errors.Is(err, errCacheWriterUnproven)
}

func (m *Manager) requireCacheWriterAvailable(repositoryID int64) error {
	hold, err := m.readCacheWriterHold(repositoryID)
	if err != nil || !cacheWriterMayReuse(hold) {
		return errCacheWriterUnproven
	}
	return nil
}

func newCacheWriterAttemptID() string {
	return rand.Text()
}

func (m *Manager) withCacheWriterHold(repositoryID int64, work func() (string, error, fetchProcessReceipt)) (string, error, fetchProcessReceipt) {
	attemptID := newCacheWriterAttemptID()
	return withRetainedCacheWriter(
		func() error { return m.persistCacheWriterHold(repositoryID, attemptID) },
		func(completion cacheWriterCompletion) error {
			return m.settleCacheWriterHold(repositoryID, attemptID, completion)
		},
		work,
	)
}

// Caller owns the fetch gate for this entire transition. The worker cannot
// begin before the hold is persisted, and no later command may treat an
// uncertain result as a routine failure.
func withRetainedCacheWriter(begin func() error, settle func(cacheWriterCompletion) error, work func() (string, error, fetchProcessReceipt)) (string, error, fetchProcessReceipt) {
	if err := begin(); err != nil {
		return "", errCacheWriterUnproven, fetchProcessReceipt{}
	}
	result, err, receipt := work()
	switch receipt.writerCompletion {
	case cacheWriterConfirmedAbsent, cacheWriterConfirmedNotStarted:
		if settle(receipt.writerCompletion) == nil {
			return result, err, receipt
		}
	}
	return result, errors.Join(errCacheWriterUnproven, err), receipt
}
