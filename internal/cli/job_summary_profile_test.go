package cli

import (
	"os"
	"testing"
)

func TestJobSummaryPreservesProfileLikeOptionValues(t *testing.T) {
	t.Chdir(t.TempDir())
	for _, literal := range []string{"--profile", "--profiles-file"} {
		if err := os.WriteFile(literal, []byte("From file"), 0o600); err != nil {
			t.Fatal(err)
		}
		prefix := []string{"--profile=builder", "jobs", "summary-set", "job-one",
			"--expect-revision", "1", "--expect-summary-revision", "0"}
		for _, body := range []struct {
			args []string
			want string
		}{
			{[]string{"--body", literal}, literal},
			{[]string{"--body=" + literal}, literal},
			{[]string{"--body-file", literal}, "From file"},
			{[]string{"--body", "--"}, "--"},
		} {
			args := append(append([]string(nil), prefix...), body.args...)
			args = append(args, "--title", literal, "--key", literal, "--profiles-file", "fixture.json")
			got, ok := parseInvocation(args)
			if !ok || got.profile != "builder" || got.profilesFile != "fixture.json" ||
				got.mutation == nil || got.mutation.summary.Title != literal ||
				got.mutation.summary.Body != body.want || got.mutation.key != literal {
				t.Fatalf("summary option values or global options changed: %v", args)
			}
			if _, ok := parseInvocation(append(args, "--profile", "duplicate")); ok {
				t.Fatal("duplicate global profile accepted")
			}
		}
	}
}
