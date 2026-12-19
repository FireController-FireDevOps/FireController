package cli

import "testing"

func TestJobProgressPreservesProfileLikeOptionValues(t *testing.T) {
	for _, literal := range []string{"--profile", "--profiles-file"} {
		args := []string{"--profile=builder", "jobs", "update", "job-one",
			"--expect-revision", "1", "--clear-blocker", "wait-one",
			"--clear-reason", literal, "--key", "resolve", "--profiles-file", "fixture.json"}
		got, ok := parseInvocation(args)
		if !ok || got.profile != "builder" || got.profilesFile != "fixture.json" ||
			got.mutation == nil || got.mutation.patch.ClearBlocker == nil ||
			got.mutation.patch.ClearBlocker.Reason != literal {
			t.Fatalf("job update option or global value was not preserved: %v", args)
		}
	}
}
