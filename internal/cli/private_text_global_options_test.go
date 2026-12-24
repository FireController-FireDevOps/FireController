package cli

import (
	"fmt"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestPrivateTextMutationGlobalOptionsRespectEveryValueSlot(t *testing.T) {
	families := []struct {
		command, operation string
		flags              []string
	}{
		{"jobs", "create", []string{"--key", "--title", "--brief", "--brief-file", "--worker", "--status"}},
		{"inbox", "send", []string{"--key", "--to", "--body", "--body-file", "--reply-to"}},
		{"notes", "add", []string{"--key", "--worker", "--job", "--phase", "--kind", "--body", "--body-file"}},
		{"notes", "update", []string{"--key", "--worker", "--job", "--phase", "--kind", "--body", "--body-file", "--expect-revision", "--status", "--reason"}},
		{"roles", "set", []string{"--key", "--expect-revision"}},
		{"workers", "role-set", []string{"--key", "--expect-revision", "--body", "--body-file", "--worker"}},
	}
	for _, family := range families {
		for _, option := range family.flags {
			for _, literal := range []string{"--profile", "--profiles-file", "--brief", "--body"} {
				t.Run(family.command+"/"+family.operation+"/"+option+"/"+literal, func(t *testing.T) {
					args := []string{family.command, family.operation, option, literal}
					want := append([]string(nil), args...)
					args = append(args, "--profile", "admin", "--profiles-file=/fixture/profiles.json")
					got, remaining, ok := splitInvocationOptions(args)
					if !ok || got.profile != "admin" || got.profilesFile != "/fixture/profiles.json" || !reflect.DeepEqual(remaining, want) {
						t.Fatalf("literal value or actual global options lost: remaining=%v valid=%v", remaining, ok)
					}
				})
			}
		}
	}
	// Boolean note flags have no value slot, and assigned values consume no
	// following token. A real global option still follows either form.
	for _, args := range [][]string{
		{"notes", "add", "--clear-worker", "--profile", "admin"},
		{"notes", "update", "--clear-job", "--profile", "admin"},
		{"notes", "update", "--clear-phase", "--profile", "admin"},
		{"jobs", "create", "--title=--brief", "--profile", "admin"},
	} {
		got, remaining, ok := splitInvocationOptions(args)
		if !ok || got.profile != "admin" || !reflect.DeepEqual(remaining, args[:3]) {
			t.Fatalf("boolean or assigned value swallowed actual global option: %v", args)
		}
	}
}

func TestPrivateTextMutationParsesLiteralEarlierOptionValues(t *testing.T) {
	got, ok := parseInvocation([]string{"jobs", "create", "--title", "--brief", "--profile", "admin", "--key", "k"})
	if !ok || got.profile != "admin" || got.mutation == nil || got.mutation.create.Title != "--brief" || got.mutation.create.Brief != "" {
		t.Fatal("literal title lost actual profile", ok)
	}
	got, ok = parseInvocation([]string{"inbox", "send", "--key", "--body", "--profile", "admin", "--to", "worker-one", "--body", "--profiles-file"})
	if !ok || got.profile != "admin" || got.mutation == nil || got.mutation.key != "--body" || got.mutation.send.Body != "--profiles-file" {
		t.Fatal("literal send key or body lost actual profile", ok)
	}
	got, ok = parseInvocation([]string{"notes", "add", "--phase", "--body", "--profile", "admin", "--key", "k", "--body", "--profiles-file"})
	if !ok || got.profile != "admin" || got.notes == nil || got.notes.create.Phase != "--body" || got.notes.create.Body != "--profiles-file" {
		t.Fatal("literal note phase or body lost actual profile", ok)
	}
	got, ok = parseInvocation([]string{"notes", "update", "note-one", "--reason", "--body", "--profile", "admin", "--key", "k", "--expect-revision", "1", "--status", "dismissed"})
	if !ok || got.profile != "admin" || got.notes == nil || got.notes.update.StatusReason == nil || *got.notes.update.StatusReason != "--body" {
		t.Fatal("literal note reason lost actual profile", ok)
	}
}

func TestPreparedImportApplyPreservesLiteralMutationKeys(t *testing.T) {
	for _, family := range []struct {
		command, operation, previewFlag string
	}{
		{"map", "import-apply", "--preview-sha256"},
		{"import", "apply", "--preview"},
	} {
		for _, key := range []string{"--profile", "--profiles-file", "--profile=wrong", "--profiles-file=/wrong/path"} {
			for _, assigned := range []bool{false, true} {
				t.Run(family.command+"/"+key+fmt.Sprint("/assigned=", assigned), func(t *testing.T) {
					prefix := []string{family.command, family.operation, "--file", filepath.Join(t.TempDir(), "archive.json"), family.previewFlag, strings.Repeat("a", 64)}
					for _, globals := range [][]string{nil, {"--profile", "admin", "--profiles-file=/fixture/profiles.json"}} {
						args := append([]string(nil), prefix...)
						if assigned {
							args = append(args, "--key="+key)
						} else {
							args = append(args, "--key", key)
						}
						args = append(args, globals...)
						got, ok := parseInvocation(args)
						if !ok {
							t.Fatalf("valid literal mutation key rejected: %q", key)
						}
						var actualKey string
						switch family.command {
						case "map":
							if got.mapImport == nil {
								t.Fatal("map mutation missing")
							}
							actualKey = got.mapImport.key
						case "import":
							if got.coordinationImport == nil {
								t.Fatal("coordination mutation missing")
							}
							actualKey = got.coordinationImport.key
						}
						if actualKey != key {
							t.Fatalf("key changed: got %q want %q", actualKey, key)
						}
						if len(globals) == 0 {
							if got.hasProfile || got.hasProfilesFile {
								t.Fatal("key interpreted as global option")
							}
						} else if !got.hasProfile || got.profile != "admin" || !got.hasProfilesFile || got.profilesFile != "/fixture/profiles.json" {
							t.Fatal("actual global options lost or replaced")
						}
					}
				})
			}
		}
	}
}
