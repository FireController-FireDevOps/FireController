package cli

import (
	"bytes"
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
