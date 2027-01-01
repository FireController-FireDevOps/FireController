package publicsite

import (
	"context"
	"database/sql"
	"errors"
	"testing"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/core"
)

func TestRefreshPreservesWriterDeadlineForSmallerBatch(t *testing.T) {
	f := newPublicationFixture(t)
	// The observer can reach this lookup just as its write expires, even
	// when there is no public page. Replay the boundary without a timed sleep.
	err := f.store.BackgroundWrite(t.Context(), func(ctx context.Context, tx *sql.Tx) error {
		expired, cancel := context.WithDeadline(ctx, time.Now().Add(-time.Second))
		defer cancel()
		return Refresh(expired, tx, f.project, nil)
	})
	var failure *core.Error
	if !errors.As(err, &failure) || failure.Code != "overloaded" {
		t.Fatalf("expected a retryable write deadline, got %v", err)
	}
}
