package clientupdate

import (
	"os"
	"slices"
	"strings"
	"testing"
)

func TestTrialCommandFiltersProfile(t *testing.T) {
	// Keep this test non-parallel: it replaces the process environment.
	original := os.Environ()
	t.Cleanup(func() {
		os.Clearenv()
		for _, entry := range original {
			key, value, ok := strings.Cut(entry, "=")
			if ok && key != "" {
				if err := os.Setenv(key, value); err != nil {
					t.Errorf("restore environment: %v", err)
				}
			}
		}
	})
	os.Clearenv()
	t.Setenv("FC_PROFILE", "other")
	program, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	command := trialCommand(t.Context(), program)
	if command.Env == nil || len(command.Env) != 0 {
		t.Fatalf("expected explicit empty trial environment, got %#v", command.Env)
	}

	t.Setenv("FC_PROFILE_EXTRA", "keep")
	t.Setenv("OTHER", "keep-too")
	command = trialCommand(t.Context(), program)
	want := []string{"FC_PROFILE_EXTRA=keep", "OTHER=keep-too"}
	slices.Sort(command.Env)
	if !slices.Equal(command.Env, want) {
		t.Fatalf("expected other entries unchanged, got %#v", command.Env)
	}
}
