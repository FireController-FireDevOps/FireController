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

// Upgrade steps come and go with the schema, so this checks the runner itself.
func TestEnsureSchemaRunsOnlyTheMissingSteps(t *testing.T) {
	store, err := Open(t.Context(), filepath.Join(t.TempDir(), "private"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	const domain = "project_tracking"
	base := domainVersions()[domain]
	set := func(version int) {
		t.Helper()
		if _, err := store.DB().Exec(`INSERT OR REPLACE INTO metadata(key,value) VALUES('schema:'||?,CAST(? AS TEXT))`, domain, version); err != nil {
			t.Fatal(err)
		}
	}
	version := func() (got int) {
		t.Helper()
		if err := store.DB().QueryRow(`SELECT value FROM metadata WHERE key='schema:'||?`, domain).Scan(&got); err != nil {
			t.Fatal(err)
		}
		return got
	}
	refused := func(steps ...[]string) {
		t.Helper()
		before := version()
		var failure *Error
		if err := store.EnsureSchema(t.Context(), domain, steps...); !errors.As(err, &failure) || failure.Code != "schema_unsupported" || version() != before {
			t.Fatalf("version %d with %d steps: %v, now %d", before, len(steps), err, version())
		}
	}
	older, newer := []string{`CREATE TABLE step_older(x)`}, []string{`CREATE TABLE step_newer(x)`}
	set(base - 1)
	refused()
	for range 2 {
		if err := store.EnsureSchema(t.Context(), domain, older, newer); err != nil || version() != base {
			t.Fatalf("upgrade ended at %d, want %d: %v", version(), base, err)
		}
	}
	var made string
	if err := store.DB().QueryRow(`SELECT group_concat(name) FROM sqlite_schema WHERE name LIKE 'step_%'`).Scan(&made); err != nil || made != "step_newer" {
		t.Fatalf("one version behind ran %q: %v", made, err)
	}
	set(base - 3)
	refused(older, newer)
	set(base + 1)
	refused(older, newer)
}

func TestCheckPrivateDataDirectoryRejectsBlankPath(t *testing.T) {
	var failure *Error
	if err := CheckPrivateDataDirectory(" \t "); !errors.As(err, &failure) ||
		failure.Code != "configuration_invalid" || failure.Message != "A private data directory is required." {
		t.Fatalf("not a blank-path refusal: %v", err)
	}
}
