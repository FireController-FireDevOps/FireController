package cli

import (
	"github.com/FireController-FireDevOps/FireController/internal/settingsmodel"
	"testing"
)

func TestSettingWriteNeedsRevisionAndKey(t *testing.T) {
	for _, args := range [][]string{{"--key", "k"}, {"--expect-revision", "0"}, {"--key", "k", "--expect-revision", "-1"}, {"--key", "k", "--expect-revision", "0"}} {
		in, ok := parseSettings("set", append([]string{settingsmodel.AutoRestack, "off"}, args...))
		if want := len(args) == 4 && args[3] == "0"; ok != want || ok && (*in.expected != 0 || in.scope != "instance") {
			t.Fatal(args, in, ok)
		}
	}
}
