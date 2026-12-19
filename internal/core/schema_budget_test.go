package core

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestSchemaMigrationOptionRejectsBeforeFilesystemWork(t *testing.T) {
	for _, timeout := range []time.Duration{-time.Second, 0, 24*time.Hour + time.Nanosecond} {
		t.Run(timeout.String(), func(t *testing.T) {
			dir := filepath.Join(t.TempDir(), "absent")
			store, err := Open(t.Context(), dir, WithSchemaMigrationTimeout(timeout))
			var failure *Error
			if store != nil || !errors.As(err, &failure) || failure.Code != "configuration_invalid" {
				t.Fatalf("invalid migration budget accepted: %v", err)
			}
			if _, err := os.Stat(dir); !errors.Is(err, os.ErrNotExist) {
				t.Fatal("invalid open option performed filesystem work", err)
			}
		})
	}
}

func TestSchemaMigrationBudgetKeepsCurrentDomainsUsable(t *testing.T) {
	for _, tc := range []struct {
		name    string
		want    time.Duration
		options []OpenOption
	}{
		{"default", DefaultSchemaMigrationTimeout, nil},
		{"explicit", time.Minute, []OpenOption{WithSchemaMigrationTimeout(time.Minute)}},
		{"maximum", 24 * time.Hour, []OpenOption{WithSchemaMigrationTimeout(24 * time.Hour)}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store, err := Open(t.Context(), filepath.Join(t.TempDir(), "private"), tc.options...)
			if err != nil {
				t.Fatal(err)
			}
			defer store.Close()
			if got := store.schemaMigrationTimeout; got != tc.want {
				t.Fatalf("startup domain budget = %s, want %s", got, tc.want)
			}
			for _, domain := range []string{"job_progress_retention", "project_presentation"} {
				if err := store.EnsureSchema(t.Context(), domain); err != nil {
					t.Fatalf("current %s schema was not accepted: %v", domain, err)
				}
			}
			if writeTimeout != 2*time.Second {
				t.Fatal("startup option changed the ordinary foreground write budget")
			}
		})
	}
}
