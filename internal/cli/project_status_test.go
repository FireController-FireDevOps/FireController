package cli

import (
	"slices"
	"testing"
)

func TestProjectStatusCommandsParse(t *testing.T) {
	const worker = "worker_0123456789abcdef0123456789abcdef"
	for _, args := range [][]string{
		{"reviews", "next"}, {"reviews", "progress", "41", "42"}, {"health", "stuck"}, {"health", "backups"}, {"health", "computers"},
		{"jobs", "changes"}, {"jobs", "changes", "--days", "7"}, {"jobs", "changes", "--days=7"},
		{"workers", "wake-location"}, {"workers", "wake-location", worker},
		{"workers", "inboxes"},
	} {
		if _, ok := parseProjectStatus(args[0]+" "+args[1], args[2:]); !ok {
			t.Errorf("refused %q", args)
		}
	}
	call, _ := parseProjectStatus("reviews progress", []string{"41", "42"})
	if !slices.Equal(call.pulls, []int64{41, 42}) {
		t.Errorf("pulls = %v", call.pulls)
	}
	for _, args := range [][]string{
		{"reviews", "next", "41"}, {"reviews", "progress"}, {"reviews", "progress", "41", "41"}, {"reviews", "progress", "x"},
		{"health", "stuck", "--all"}, {"health", "computers", "x"}, {"jobs", "changes", "--days", "31"}, {"jobs", "changes", "--days"}, {"jobs", "changes", "7"},
		{"workers", "wake-location", "bad id"}, {"reviews", "policy", "--all"},
		{"workers", "rename", worker, "--name", "New", "--key", "rename-1"},
	} {
		if _, ok := parseProjectStatus(args[0]+" "+args[1], args[2:]); ok {
			t.Errorf("accepted %q", args)
		}
	}
}
