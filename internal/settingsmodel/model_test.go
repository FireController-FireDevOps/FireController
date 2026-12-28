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
