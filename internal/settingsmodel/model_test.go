package settingsmodel

import (
	"strings"
	"testing"
)

func TestStoredSettingsRemainCompatible(t *testing.T) {
	all := Settings()
	seen := map[string]bool{}
	for _, d := range all {
		if seen[d.Key] {
			t.Fatal("repeated descriptor", d.Key)
		}
		seen[d.Key] = true
	}
	for _, key := range []string{AutoRestack, HostedDispatch, CLIDispatch, JobQuietTimeout, WorkerLaunchDeadline, CoordinatorFeed, RoutineWakeIntervalPrefix + "worker_" + strings.Repeat("a", 32)} {
		d, ok := Lookup(key)
		if !ok || !d.ValidValue(d.Default) {
			t.Fatal(key, d)
		}
		got, ok := StoredDescriptor(d.StorageKey())
		if !ok || got.Key != key || !got.ValidValue(d.Default) {
			t.Fatal(got)
		}
		if got.ValidScope("instance") && got.WriteAuthority["instance"] != "operations_manager" {
			t.Fatal(got)
		}
	}
	d, _ := Lookup(JobQuietTimeout)
	if d.Default != "14400" || d.ValidValue("0") || d.ValidValue("01") || !d.ValidValue("2592000") || d.ValidValue("2592001") {
		t.Fatal(d)
	}
	feed, _ := Lookup(CoordinatorFeed)
	if !feed.ValidValue(Quiet) || feed.ValidScope("instance") {
		t.Fatal(feed)
	}
	newKey, _ := Lookup(IntegrationBranch)
	if got, ok := StoredDescriptor(newKey.StorageKey()); !ok || got.Key != IntegrationBranch {
		t.Fatal("missing integration branch descriptor")
	}
	if _, ok := StoredDescriptor(newKey.StorageKey() + ".unknown"); ok {
		t.Fatal("uninstalled storage key accepted")
	}
}

func TestSettingsListsRequireOneJSONValue(t *testing.T) {
	for _, tc := range []struct {
		key, list string
		parse     func(string) error
	}{
		{FullCIMore, `[{"workflow":"ci.yml","label":"run-ci","status":"CI"}]`, func(value string) error {
			_, err := ParseFullCISets(value)
			return err
		}},
		{AutoEnroll, `[{"author_id":1,"rounds":{"cli":{"closed":true}}}]`, func(value string) error {
			_, err := ParseAutoEnrollRules(value)
			return err
		}},
	} {
		t.Run(tc.key, func(t *testing.T) {
			desc, ok := Lookup(tc.key)
			if !ok || !desc.ValidValue(tc.list) || !desc.ValidValue("") {
				t.Fatal("expected a valid list and the empty reset value")
			}
			for _, value := range []string{
				tc.list + " \t\r\n",
				"\n[\r\n\t" + tc.list[1:len(tc.list)-1] + "\n]\t",
			} {
				if err := tc.parse(value); err != nil {
					t.Fatal(err)
				}
				if !desc.ValidValue(value) {
					t.Errorf("descriptor refused valid structural JSON whitespace: %q", value)
				}
			}
			for _, suffix := range []string{"]", "}", " }", " null", " []", " {"} {
				if tc.parse(tc.list+suffix) == nil || desc.ValidValue(tc.list+suffix) {
					t.Errorf("accepted trailing input %q", suffix)
				}
			}
		})
	}
}

func TestReviewPolicyWriteAuthority(t *testing.T) {
	for _, key := range []string{RequiredChannels, MaxReviewFiles, BlockOnIncoming, RoundDefaults, RoundSizeTiers} {
		d, ok := Lookup(key)
		if !ok || d.Store != StorePolicy || d.WriteAuthority["project"] != "project_write" {
			t.Errorf("policy setting %s has write authority %v", key, d.WriteAuthority)
		}
	}
}

// Every review setting is listed, so a new one has to be sorted on purpose.
func TestEverydayReviewSettingsNeedOnlyProjectWrite(t *testing.T) {
	managers := []string{
		AutoRestack, IntegrationBranch, IntegrationReport, FullCIWorkflow, FullCILabel, FullCIStatus, FullCIMore,
		HostedDispatch, CLIDispatch, SummaryPosts, BaseRepair,
	}
	writers := []string{
		FullCIStackDepth, PollOpenSeconds, PollCISeconds, CLIPrepare, HostedPrepare, DispatchBudget, GitFetchBudget,
		ReviewPaused, ReviewMode, ReviewQueueSort, ReviewChannels, AutomaticHosted, AutomaticCLI, AutoEnroll,
		RequiredChannels, MaxReviewFiles, BlockOnIncoming, RoundDefaults, RoundSizeTiers,
	}
	want := map[string]string{}
	for _, key := range managers {
		want[key] = "project_admin"
	}
	for _, key := range writers {
		want[key] = "project_write"
	}
	for _, d := range Settings() {
		if !strings.HasPrefix(d.Key, Prefix+"review.") || !d.ValidScope("project") {
			continue
		}
		if got := d.WriteAuthority["project"]; got != want[d.Key] {
			t.Errorf("%s needs %q for a project value, want %q", d.Key, got, want[d.Key])
		}
		if d.ValidScope("instance") && d.WriteAuthority["instance"] != "operations_manager" {
			t.Errorf("%s has instance authority %q", d.Key, d.WriteAuthority["instance"])
		}
		delete(want, d.Key)
	}
	if len(want) != 0 {
		t.Error("review settings missing from the registry", want)
	}
}

func TestJSONSettingWhitespacePreservesTextSafety(t *testing.T) {
	for _, tc := range []struct {
		key, list string
		limit     int
	}{
		{FullCIMore, `[{"workflow":"ci.yml","label":"run-ci","status":"CI"}]`, 240},
		{AutoEnroll, `[{"author_id":1,"login":"bot","rounds":{"cli":{"closed":true}}}]`, MaxTextBytes},
	} {
		t.Run(tc.key, func(t *testing.T) {
			desc, _ := Lookup(tc.key)
			atLimit := tc.list + strings.Repeat(" ", tc.limit-len(tc.list))
			if !desc.ValidValue(atLimit) || desc.ValidValue(atLimit+" ") {
				t.Fatal("JSON setting byte limit changed")
			}
			for _, invalid := range []string{"\v", "\f", "\x00", "\x7f", "\u0085", "\xff"} {
				if desc.ValidValue(tc.list + invalid) {
					t.Errorf("accepted invalid JSON whitespace %q", invalid)
				}
			}
			// A raw newline, tab or carriage return within a JSON string
			// is not structural whitespace. Invalid UTF-8 and literal C1
			// controls must remain rejected even if JSON can decode them.
			var marker string
			if tc.key == FullCIMore {
				marker = "run-ci"
			} else {
				marker = "bot"
			}
			for _, invalid := range []string{"\n", "\t", "\r", "\u0085", "\xff"} {
				if desc.ValidValue(strings.Replace(tc.list, marker, "a"+invalid+"b", 1)) {
					t.Errorf("accepted unsafe string content %q", invalid)
				}
			}
		})
	}
	for _, key := range []string{FullCILabel, FullCIStatus, WatchedBranches} {
		desc, _ := Lookup(key)
		for _, c := range []string{"\t", "\r", "\n", "\u0085", "\xff"} {
			if desc.ValidValue("a" + c + "b") {
				t.Errorf("%s accepted control or invalid UTF-8 %q", key, c)
			}
		}
	}
}

func TestDecodedAutoEnrollLoginTextSafety(t *testing.T) {
	desc, _ := Lookup(AutoEnroll)
	for _, tc := range []struct {
		name, encoded string
		valid         bool
	}{
		{"omitted", "", true},
		{"empty", `,"login":""`, true},
		{"ordinary", `,"login":"sample name"`, true},
		{"unicode", `,"login":"café"`, true},
		{"spaces", `,"login":" sample "`, true},
		{"nul", `,"login":"\u0000"`, false},
		{"tab", `,"login":"\t"`, false},
		{"c1", `,"login":"\u0085"`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			list := `[{"author_id":1` + tc.encoded + `,"rounds":{"cli":{"closed":true}}}]`
			_, err := ParseAutoEnrollRules(list)
			if (err == nil) != tc.valid || desc.ValidValue(list) != tc.valid {
				t.Errorf("decoded login validation disagrees with expected text safety")
			}
		})
	}
}
