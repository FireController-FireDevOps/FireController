package cli

import (
	"github.com/FireController-FireDevOps/FireController/internal/settingsmodel"
	"strings"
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

func TestSettingLiteralAndDescriptorValue(t *testing.T) {
	longRules := `[{"author_id":1,"login":"` + strings.Repeat("a", 80) + `","rounds":{"cli":{"closed":true}}},{"author_id":2,"login":"` + strings.Repeat("b", 80) + `","rounds":{"hosted":{"closed":true}}}]`
	if len(longRules) <= 240 {
		t.Fatal("fixture must exceed ordinary variable limit")
	}
	for _, tc := range []struct {
		name, key, value string
		args             []string
		valid            bool
		scope            string
	}{
		{"literal-project", settingsmodel.FullCILabel, "--project", []string{"--project", "--expect-revision", "7", "--key=k", "--", settingsmodel.FullCILabel, "--project"}, true, "project"},
		{"literal-key", settingsmodel.FullCILabel, "--key=fake", []string{settingsmodel.FullCILabel, "--project", "--expect-revision=7", "--key=k", "--", "--key=fake"}, true, "project"},
		{"empty", settingsmodel.FullCILabel, "", []string{settingsmodel.FullCILabel, "", "--project", "--key=k", "--expect-revision=7"}, true, "project"},
		{"long-rules", settingsmodel.AutoEnroll, longRules, []string{settingsmodel.AutoEnroll, longRules, "--project", "--key=k", "--expect-revision=7"}, true, "project"},
		{"normal-instance", settingsmodel.AutoRestack, "off", []string{settingsmodel.AutoRestack, "off", "--key=k", "--expect-revision=7"}, true, "instance"},
		{"missing-project", settingsmodel.FullCILabel, "--project", []string{"--key=k", "--expect-revision=7", "--", settingsmodel.FullCILabel, "--project"}, false, ""},
		{"duplicate-project", settingsmodel.FullCILabel, "label", []string{settingsmodel.FullCILabel, "label", "--project", "--project", "--key=k", "--expect-revision=7"}, false, ""},
		{"duplicate-key", settingsmodel.FullCILabel, "label", []string{settingsmodel.FullCILabel, "label", "--project", "--key=k", "--key=k2", "--expect-revision=7"}, false, ""},
		{"flags-after-marker", settingsmodel.FullCILabel, "label", []string{"--project", "--expect-revision=7", "--", settingsmodel.FullCILabel, "label", "--key=k"}, false, ""},
		{"invalid-enum", settingsmodel.AutoRestack, "", []string{settingsmodel.AutoRestack, "", "--key=k", "--expect-revision=7"}, false, ""},
		{"invalid-text", settingsmodel.FullCILabel, "bad\nlabel", []string{settingsmodel.FullCILabel, "bad\nlabel", "--project", "--key=k", "--expect-revision=7"}, false, ""},
		{"overlong-text", settingsmodel.WatchedBranches, strings.Repeat("a", settingsmodel.MaxTextBytes+1), []string{settingsmodel.WatchedBranches, strings.Repeat("a", settingsmodel.MaxTextBytes+1), "--project", "--key=k", "--expect-revision=7"}, false, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			in, ok := parseSettings("set", tc.args)
			if ok != tc.valid {
				t.Fatalf("validity got %v, want %v", ok, tc.valid)
			}
			if ok && (in.name != tc.key || in.value != tc.value || in.scope != tc.scope || in.key != "k" || in.expected == nil || *in.expected != 7) {
				t.Fatalf("wrong invocation: %+v", in)
			}
		})
	}
}
