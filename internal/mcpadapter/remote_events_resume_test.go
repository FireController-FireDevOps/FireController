package mcpadapter

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/core"
)

func TestEventSubscriptionsResumeAfterAFailedRead(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	reads, resumed := 0, 0
	resumeEventSubscriptions(ctx, time.Millisecond, func(context.Context) ([]core.ConnectorEventSubscription, error) {
		if reads++; reads == 1 {
			return nil, errors.New("storage busy")
		}
		return []core.ConnectorEventSubscription{{ID: "sub_one"}}, nil
	}, func(id string) {
		if resumed++; id != "sub_one" || resumed == 2 {
			cancel()
		}
	})
	if reads != 3 || resumed != 2 {
		t.Fatalf("reads=%d resumed=%d, want 3 and 2", reads, resumed)
	}
}
