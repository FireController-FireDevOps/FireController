//go:build !windows

package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestRequiredHelperRollbackFailureStopsStartup(t *testing.T) {
	for _, tc := range []struct {
		name       string
		restored   bool
		cancel     bool
		installed  bool
		executeErr error
		want       error
		calls      int
	}{
		{"rollback exec fails", true, false, true, os.ErrPermission, os.ErrPermission, 1},
		{"rollback file disappeared", true, false, false, nil, os.ErrNotExist, 0},
		{"rollback exec unexpectedly returns", true, false, true, nil, nil, 1},
		{"canceled rollback", true, true, true, nil, context.Canceled, 0},
		{"ordinary bookkeeping failure stays nonfatal", false, false, true, nil, nil, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "fc-wake")
			if tc.installed {
				if err := os.WriteFile(path, []byte("restored"), 0700); err != nil {
					t.Fatal(err)
				}
			}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			if tc.cancel {
				cancel()
			}
			calls := 0
			u := &selfUpdate{managed: true, executable: path, revision: "rejected", execute: func(string, []string, []string) error { calls++; return tc.executeErr }}
			defer u.closeAttempted()
			err := u.startTrial(ctx, "key", func(context.Context, string, string, os.FileInfo) (bool, string, error) {
				return tc.restored, "", errors.New("bookkeeping error")
			})
			if tc.restored && err == nil || !tc.restored && err != nil {
				t.Fatalf("unexpected startup result: %v", err)
			}
			if tc.want != nil && !errors.Is(err, tc.want) {
				t.Fatalf("want %v, got %v", tc.want, err)
			}
			if calls != tc.calls {
				t.Fatalf("exec calls %d want %d", calls, tc.calls)
			}
		})
	}
}
