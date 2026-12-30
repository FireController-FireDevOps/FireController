package core

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestSnapshotIndependentFailureHasNoInterruptionCause(t *testing.T) {
	store, err := Open(t.Context(), filepath.Join(t.TempDir(), "source"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	for _, tc := range []struct {
		name      string
		writeback error
		want      error
	}{
		{"independent", errors.New("synthetic writeback failure"), nil},
		{"only cancellation", nil, context.Canceled},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			parent := filepath.Join(t.TempDir(), "staging")
			if err := os.Mkdir(parent, 0700); err != nil {
				t.Fatal(err)
			}
			dst := filepath.Join(parent, "snapshot.sqlite")
			err := snapshotDatabase(ctx, store.db, dst, func(context.Context, *os.File) func() error {
				return func() error { cancel(); return tc.writeback }
			})
			receiptCode(t, err, "backup_unavailable")
			if cause := SnapshotInterruptionCause(err); cause != tc.want {
				t.Fatalf("cause=%v want=%v err=%v", cause, tc.want, err)
			}
			if _, err := os.Lstat(dst); !os.IsNotExist(err) {
				t.Fatal("snapshot was not cleaned", err)
			}
		})
	}
}
