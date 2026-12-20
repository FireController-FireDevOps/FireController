package cli

import (
	"strings"
	"testing"
)

func TestCIWatchMainJobCLIExactSelector(t *testing.T) {
	base := []string{"--target", "42:" + strings.Repeat("a", 40) + ":" + strings.Repeat("b", 40)}
	call, ok := parseCIWatch(append(base, "--main-job", "42:101:Smoke: Linux", "--return-on-start", "42"))
	if !ok || len(call.targets) != 1 || call.targets[0].MainJob == nil || call.targets[0].MainJob.Name != "Smoke: Linux" || call.targets[0].MainJob.WorkflowID != 101 || !call.targets[0].MainJob.ReturnOnStart {
		t.Fatalf("the CLI did not preserve the exact name and workflow: %#v", call)
	}
	for _, flags := range [][]string{
		{"--return-on-start", "42"},
		{"--main-job", "42:101:Smoke", "--return-on-start", "43"},
		{"--main-job", "42:101:Smoke", "--main-job", "42:102:Smoke"},
	} {
		if _, ok := parseCIWatch(append(base, flags...)); ok {
			t.Fatalf("accepted missing or ambiguous selector %v", flags)
		}
	}
}
