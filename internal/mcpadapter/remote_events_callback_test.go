package mcpadapter

import (
	"context"
	"errors"
	"fmt"
	"testing"
)

func TestCallbackFailureClassIsCategorical(t *testing.T) {
	for _, test := range []struct {
		err  error
		want string
	}{
		{nil, "http_status"},
		{fmt.Errorf("callback operation: %w", context.Canceled), "canceled"},
		{fmt.Errorf("callback operation: %w", context.DeadlineExceeded), "timeout"},
		{errors.New("ordinary connection unavailable"), "transport"},
	} {
		if got := callbackFailureClass(test.err); got != test.want {
			t.Fatalf("failure class = %q, want %q", got, test.want)
		}
	}
}
