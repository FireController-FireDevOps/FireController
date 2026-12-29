package mcpadapter

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/core"
)

func TestEventSubscriptionsResumeAfterAFailedRead(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	reads, resumed := 0, 0
	sub := core.ConnectorEventSubscription{ID: "sub_one", CredentialID: "credential_one", CreationID: "creation_one"}
	resumeEventSubscriptions(ctx, time.Millisecond, func(context.Context) ([]core.ConnectorEventSubscription, error) {
		if reads++; reads == 1 {
			return nil, errors.New("storage busy")
		}
		return []core.ConnectorEventSubscription{sub}, nil
	}, func(key core.ConnectorEventKey) {
		resumed++
		if key != sub.Key() {
			t.Fatalf("wrong subscription %v", key)
		}
	})
	if reads != 2 || resumed != 1 {
		t.Fatalf("reads=%d resumed=%d, want 2 and 1", reads, resumed)
	}
}
