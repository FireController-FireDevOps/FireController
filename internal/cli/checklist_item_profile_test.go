package cli

import "testing"

func TestChecklistItemDelimiterPreservesProfileLikeIDs(t *testing.T) {
	prefix := []string{"--profile", "builder", "--profiles-file=/fixture/profiles.json", "jobs", "checklist-item", "--done", "true", "--expect-checklist-revision", "1", "--key", "toggle"}
	for _, item := range []string{"--profile", "--profiles-file"} {
		args := append(prefix[:len(prefix):len(prefix)], "--", "job-one", item)
		got, ok := parseInvocation(args)
		if !ok || got.profile != "builder" || got.profilesFile != "/fixture/profiles.json" || got.mutation == nil || got.mutation.itemID != item || got.mutation.id != "job-one" {
			t.Errorf("literal ID %q did not survive global option parsing", item)
		}
	}
	if _, ok := parseInvocation(append(prefix, "--unknown", "--", "job-one", "--profile")); ok {
		t.Fatal("unknown flag before -- was accepted")
	}
}

func TestJobUpdateLiteralDoubleDashDoesNotHideProfile(t *testing.T) {
	for _, brief := range [][]string{{"--brief", "--"}, {"--brief=--"}} {
		args := append([]string{"jobs", "update", "job-one"}, brief...)
		args = append(args, "--expect-revision", "1", "--key", "edit", "--profile", "builder", "--profiles-file=/fixture/profiles.json")
		got, ok := parseInvocation(args)
		if !ok || got.profile != "builder" || got.profilesFile != "/fixture/profiles.json" ||
			got.mutation == nil || got.mutation.patch.Brief == nil || *got.mutation.patch.Brief != "--" {
			t.Fatalf("literal -- did not survive option parsing: %v", args)
		}
	}
}
