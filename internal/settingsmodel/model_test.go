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
	for _, key := range []string{AutoRestack, HostedDispatch, CLIDispatch, JobQuietTimeout, WorkerLaunchDeadline, ContactFeed, RoutineWakeIntervalPrefix + "worker_" + strings.Repeat("a", 32)} {
		d, ok := Lookup(key)
		if !ok || !d.ValidValue(d.Default) {
			t.Fatal(key, d)
		}
		got, ok := StoredDescriptor(d.StorageKey())
		if !ok || got.Key != key || !got.ValidValue(d.Default) {
			t.Fatal(got)
		}
		if got.ValidScope("instance") && got.WriteAuthority["instance"] != "instance_admin" {
			t.Fatal(got)
		}
	}
	d, _ := Lookup(JobQuietTimeout)
	if d.Default != "7200" || d.ValidValue("0") || d.ValidValue("01") || !d.ValidValue("2592000") || d.ValidValue("2592001") {
		t.Fatal(d)
	}
	feed, _ := Lookup(ContactFeed)
	if !feed.ValidValue(Quiet) || feed.ValidScope("instance") {
		t.Fatal(feed)
	}
	newKey, _ := Lookup(IntegrationBranch)
	if _, ok := StoredDescriptor(newKey.StorageKey()); ok {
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
			if err := tc.parse(tc.list + " \t\r\n"); err != nil {
				t.Fatal(err)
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
		if !ok || d.Store != StorePolicy || d.WriteAuthority["project"] != "project_admin" {
			t.Errorf("policy setting %s has write authority %v", key, d.WriteAuthority)
		}
	}
}
