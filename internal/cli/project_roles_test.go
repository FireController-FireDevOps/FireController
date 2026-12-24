package cli

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestProjectRoleCLIUsesRealParserAndLocalHelp(t *testing.T) {
	for _, args := range [][]string{{"roles", "list"}, {"roles", "set", "contact", "worker_a", "--expect-revision", "0", "--key", "same"}, {"roles", "set", "contact", "--vacate", "--expect-revision", "1", "--key", "same"}, {"roles", "history", "contact", "--limit", "1"}, {"workers", "role", "--worker", "worker_a"}, {"workers", "role-set", "--expect-revision", "1", "--body", "Exact text", "--key", "same"}} {
		if _, ok := parseInvocation(args); !ok {
			t.Fatal(args)
		}
		var out, err bytes.Buffer
		if n := RunContext(t.Context(), append([]string{}, args[0], args[1], "--help"), nil, &out, &err); n != 0 || err.Len() != 0 {
			t.Fatal(args, n, err.String())
		}
	}
	for _, args := range [][]string{{"roles", "set", "contact", "worker_a", "--expect-revision", "0"}, {"roles", "set", "contact", "worker_a", "--vacate", "--expect-revision", "0", "--key", "same"}, {"roles", "history", "arbitrary role"}, {"workers", "role", "--worker"}, {"workers", "role-set", "--expect-revision", "1", "--body", "before", "--body-file", "elsewhere", "--key", "same"}} {
		if _, ok := parseInvocation(args); ok {
			t.Fatal("accepted", args)
		}
	}
}

func TestRoleMutationsPreserveGlobalLookingValues(t *testing.T) {
	call, ok := parseInvocation([]string{"--profile", "local", "roles", "set", "contact", "worker_a", "--expect-revision", "0", "--key", "--profile"})
	if !ok || call.profile != "local" || call.roles.key != "--profile" {
		t.Fatalf("role key consumed as global option: %+v", call)
	}
	call, ok = parseInvocation([]string{"workers", "role-set", "--expect-revision", "1", "--body", "--profiles-file", "--key", "same", "--profile", "local"})
	if !ok || call.profile != "local" || call.mutation.roleBrief.Body != "--profiles-file" {
		t.Fatalf("role body consumed as global option: %+v", call)
	}
}

func TestRoleAssignmentRetainedWorkerAndSelectorBoundary(t *testing.T) {
	for _, worker := range []string{"retained%worker", strings.Repeat("w", 256)} {
		call, ok := parseInvocation([]string{"roles", "set", "contact", worker, "--expect-revision", "0", "--key", "same"})
		if !ok || call.roles.worker != worker {
			t.Fatalf("valid retained worker rejected: %q", worker)
		}
	}
	for _, worker := range []string{" worker", "worker ", strings.Repeat("w", 257), string([]byte{0xff})} {
		if _, ok := parseInvocation([]string{"roles", "set", "contact", worker, "--expect-revision", "0", "--key", "same"}); ok {
			t.Fatalf("invalid holder accepted: %q", worker)
		}
	}
	if _, ok := parseInvocation([]string{"workers", "role", "--worker", "retained%worker"}); ok {
		t.Fatal("broadened a route selector")
	}
}

func TestWorkerRoleBodyFileDiagnosticRetainsPrivateInput(t *testing.T) {
	for _, spec := range []struct{ name, body, want string }{
		{"missing", "", "does not exist"},
		{"oversized", strings.Repeat("x", 8193), "limit is 8192 bytes"},
	} {
		t.Run(spec.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "PRIVATE_INPUT.txt")
			if spec.name != "missing" {
				if err := os.WriteFile(path, []byte(spec.body), 0600); err != nil {
					t.Fatal(err)
				}
			}
			var out, stderr bytes.Buffer
			code := RunContext(t.Context(), []string{"workers", "role-set", "--expect-revision", "0", "--key", "SECRET-KEY", "--body-file", path}, nil, &out, &stderr)
			if code != ExitUsage || out.Len() != 0 || !strings.Contains(stderr.String(), "--body-file") || !strings.Contains(stderr.String(), spec.want) || !strings.Contains(stderr.String(), "No request was sent") {
				t.Fatalf("expected actionable file diagnostic: %d %s %s", code, out.String(), stderr.String())
			}
			for _, secret := range []string{path, "PRIVATE_INPUT", "SECRET-KEY"} {
				if strings.Contains(stderr.String(), secret) {
					t.Fatal("diagnostic disclosed private input")
				}
			}
		})
	}
}

func TestInboxSendAddressUsesJobSuffixBound(t *testing.T) {
	job := "job:" + strings.Repeat("j", 128)
	call, ok := parseInvocation([]string{"inbox", "send", "--to", job, "--key", "same", "--body", "body"})
	if !ok || call.mutation.send.RecipientWorkerID != job {
		t.Fatal("full-length retained job address rejected")
	}
	// Pre-addressing workers could have a reserved-prefix ID, including
	// "job:" and "job:..". Exact-key recovery must reach the service.
	for _, retained := range []string{"job:", "job:.", "job:.."} {
		call, ok := parseInvocation([]string{"inbox", "send", "--to", retained, "--key", "same", "--body", "body"})
		if !ok || call.mutation.send.RecipientWorkerID != retained {
			t.Fatalf("legacy direct-send recovery rejected: %q", retained)
		}
	}
	for _, bad := range []string{"job:" + strings.Repeat("j", 129), "job:../x"} {
		if _, ok := parseInvocation([]string{"inbox", "send", "--to", bad, "--key", "same", "--body", "body"}); ok {
			t.Fatalf("invalid address accepted: %q", bad)
		}
	}
	if _, ok := parseInvocation([]string{"inbox", "send", "--to", job, "--key", "same", "--body", "body", "--reply-to", job}); ok {
		t.Fatal("broadened reply resource selector")
	}
}

func TestRoleExplicitHolderPreservesOptionLookingIdentity(t *testing.T) {
	for _, holder := range []string{"--vacate", "--profile", "--profiles-file", "--key", "--expect-revision", "--holder", "--help", "--profile=retained"} {
		for _, form := range [][]string{{"--holder=" + holder}, {"--holder", holder}} {
			args := append([]string{"--profile", "local", "roles", "set", "coordinator"}, form...)
			args = append(args, "--expect-revision", "1", "--key", "same", "--profiles-file", "/private/profiles.json")
			call, ok := parseInvocation(args)
			if !ok || call.roles.worker != holder || call.roles.expected != 1 || call.roles.key != "same" || call.profile != "local" || call.profilesFile != "/private/profiles.json" {
				t.Fatalf("holder or global options changed: %q", args)
			}
		}
	}
	for _, args := range [][]string{
		{"--holder=worker", "--vacate"},
		{"--holder", "worker", "positional"},
		{"--holder=worker", "--holder=worker"},
		{"--holder="},
		{"--holder"},
		{"--holder= worker"},
		{"--holder=" + strings.Repeat("w", 257)},
	} {
		in := append([]string{"roles", "set", "coordinator", "--expect-revision", "1", "--key", "same"}, args...)
		if _, ok := parseInvocation(in); ok {
			t.Fatalf("ambiguous/invalid explicit holder accepted: %q", in)
		}
	}
	for _, args := range []struct {
		selector []string
		worker   string
	}{{[]string{"worker_a"}, "worker_a"}, {[]string{"--vacate"}, ""}} {
		in := append([]string{"roles", "set", "coordinator", "--expect-revision", "1", "--key", "same"}, args.selector...)
		call, ok := parseInvocation(in)
		if !ok || call.roles.worker != args.worker {
			t.Fatal("legacy role syntax changed", in)
		}
	}
	var out, stderr bytes.Buffer
	if code := RunContext(t.Context(), []string{"roles", "set", "--help"}, nil, &out, &stderr); code != ExitSuccess || !strings.Contains(out.String(), "--holder") {
		t.Fatal("explicit holder missing from local help", code, out.String(), stderr.String())
	}
}

func TestWorkerRoleReadPreservesOptionLookingWorkerValue(t *testing.T) {
	for _, worker := range []string{"--profile", "--profiles-file", "--profile=retained", "--profiles-file=retained"} {
		for _, args := range [][]string{
			{"--profile", "local", "workers", "role", "--worker", worker, "--profiles-file", "/private/profiles.json"},
			{"--profiles-file", "/private/profiles.json", "workers", "role", "--worker", worker, "--profile", "local"},
		} {
			call, ok := parseInvocation(args)
			if !ok || call.roleRead == nil || *call.roleRead != worker || call.profile != "local" || call.profilesFile != "/private/profiles.json" {
				t.Fatalf("role target or global binding changed: %q", args)
			}
		}
		call, ok := parseInvocation([]string{"workers", "role-set", "--worker", worker, "--body", "Brief", "--expect-revision", "0", "--key", "same", "--profile", "local"})
		if !ok || call.mutation.targetWorker != worker || call.profile != "local" {
			t.Fatalf("existing role-set target changed: %q", worker)
		}
	}
	for _, args := range [][]string{
		{"workers", "role", "--worker"},
		{"workers", "role", "--worker", "../worker"},
		{"workers", "role", "--worker", "retained%worker"},
		{"workers", "role", "--worker", "worker-a", "--worker", "worker-b"},
		{"--profile", "local", "workers", "role", "--worker", "--profile", "--profile", "another"},
	} {
		if _, ok := parseInvocation(args); ok {
			t.Fatalf("invalid role read accepted: %q", args)
		}
	}
	call, ok := parseInvocation([]string{"workers", "role", "--profile", "local", "--profiles-file", "/private/profiles.json"})
	if !ok || call.roleRead == nil || *call.roleRead != "" || call.profile != "local" || call.profilesFile != "/private/profiles.json" {
		t.Fatal("default read or genuine globals changed")
	}
}
