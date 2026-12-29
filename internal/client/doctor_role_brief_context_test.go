package client

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestDoctorOptionalRoleBriefResultHonorsCallerContext(t *testing.T) {
	ordinary := errors.New("synthetic unavailable optional read")
	for _, test := range []struct {
		name      string
		prepare   func() (context.Context, context.CancelFunc)
		readErr   error
		wantErr   error
		wantBrief bool
	}{
		{"active success", func() (context.Context, context.CancelFunc) { return context.WithCancel(context.Background()) }, nil, nil, true},
		{"ordinary optional failure", func() (context.Context, context.CancelFunc) { return context.WithCancel(context.Background()) }, ordinary, nil, false},
		{"optional internal timeout", func() (context.Context, context.CancelFunc) { return context.WithCancel(context.Background()) }, context.DeadlineExceeded, nil, false},
		{"caller cancelled during read", func() (context.Context, context.CancelFunc) {
			ctx, cancel := context.WithCancel(context.Background())
			cancel()
			return ctx, cancel
		}, ordinary, context.Canceled, false},
		{"caller cancelled but read returned", func() (context.Context, context.CancelFunc) {
			ctx, cancel := context.WithCancel(context.Background())
			cancel()
			return ctx, cancel
		}, nil, context.Canceled, false},
		{"caller deadline during read", func() (context.Context, context.CancelFunc) {
			return context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
		}, ordinary, context.DeadlineExceeded, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			ctx, cancel := test.prepare()
			defer cancel()
			brief, err := doctorRoleBriefResult(ctx, RoleBrief{}, test.readErr)
			if !errors.Is(err, test.wantErr) || (brief != nil) != test.wantBrief {
				t.Fatalf("optional read result: brief present=%t, err=%v; want brief=%t, err=%v", brief != nil, err, test.wantBrief, test.wantErr)
			}
		})
	}
}
