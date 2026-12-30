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
		{"jobs", "questions"}, {"jobs", "questions", "--person", "Sam", "--job=job_one", "--since", "2026-12-31T00:00:00Z", "--state", "replied", "--limit", "5", "--cursor", "next"},
		{"workers", "wake-location"}, {"workers", "wake-location", worker}, {"reviews", "policy", "--effective"},
		{"workers", "rename", worker, "--expect-name", "Old", "--name", "New", "--key", "rename-1"},
	} {
		if _, ok := parseInvocation(args); !ok {
			t.Errorf("refused %q", args)
		}
	}
	call, _ := parseInvocation([]string{"reviews", "progress", "41", "42"})
	if !slices.Equal(call.projectStatus.pulls, []int64{41, 42}) {
		t.Errorf("pulls = %v", call.projectStatus.pulls)
	}
	for _, args := range [][]string{
		{"reviews", "next", "41"}, {"reviews", "progress"}, {"reviews", "progress", "41", "41"}, {"reviews", "progress", "x"},
		{"health", "stuck", "--all"}, {"health", "computers", "x"}, {"jobs", "changes", "--days", "31"}, {"jobs", "changes", "--days"}, {"jobs", "changes", "7"},
		{"jobs", "questions", "job_one"}, {"jobs", "questions", "--state", "settled"}, {"jobs", "questions", "--since", "yesterday"}, {"jobs", "questions", "--limit", "101"}, {"jobs", "questions", "--person"}, {"jobs", "questions", "--state=open", "--state=open"},
		{"workers", "wake-location", "bad id"}, {"reviews", "policy", "--all"},
		{"workers", "rename", worker, "--name", "New", "--key", "rename-1"},
	} {
		if _, ok := parseInvocation(args); ok {
			t.Errorf("accepted %q", args)
		}
	}
}
