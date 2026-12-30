package core

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestSnapshotInterruptionPreservesIndependentWritebackFailure(t *testing.T) {
	store, err := Open(t.Context(), filepath.Join(t.TempDir(), "source"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	for _, hard := range []bool{false, true} {
		name := "pure"
		if hard {
			name = "hard"
		}
		t.Run(name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			parent := filepath.Join(t.TempDir(), "staging")
			if err := os.Mkdir(parent, 0700); err != nil {
				t.Fatal(err)
			}
			destination := filepath.Join(parent, "snapshot.sqlite")
			err := snapshotDatabase(ctx, store.db, destination, func(context.Context, *os.File) func() error {
				return func() error {
					cancel()
					if hard {
						return errors.New("synthetic independent writeback failure")
					}
					return nil
				}
			})
			var failure *Error
			if !errors.As(err, &failure) || failure.Code != "backup_unavailable" {
				t.Fatal("public error changed", err)
			}
			if (SnapshotInterruptionCause(err) == context.Canceled) == hard {
				t.Fatalf("snapshot interruption provenance wrong: hard=%t %v", hard, err)
			}
			if _, err := os.Lstat(destination); !os.IsNotExist(err) {
				t.Fatal("snapshot was not cleaned", err)
			}
		})
	}
}
