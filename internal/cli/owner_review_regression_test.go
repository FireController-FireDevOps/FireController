package cli

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/FireController-FireDevOps/FireController/internal/client"
)

func TestOwnerReviewInboxOptionValues(t *testing.T) {
	for _, args := range [][]string{
		{"inbox", "list", "--worker", "--unread"},
		{"inbox", "ack", "message-one", "--key", "--worker"},
		{"inbox", "ack", "message-one", "--key", "good", "--worker", "--key"},
	} {
		if _, ok := parseInvocation(args); ok {
			t.Errorf("accepted missing option value: %v", args)
		}
	}
	for _, args := range [][]string{
		{"inbox", "list", "--worker=--unread"},
		{"inbox", "ack", "message-one", "--key=--key"},
	} {
		if _, ok := parseInvocation(args); !ok {
			t.Errorf("rejected explicit value: %v", args)
		}
	}
}
func TestOwnerReviewPrivateInputDiagnostics(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	for _, in := range []*ownerManagementInvocation{{credentialFile: "/missing"}, {file: "/missing"}} {
		if err := prepareOwnerManagement(ctx, in); !errors.Is(err, context.Canceled) {
			t.Fatalf("cancellation replaced: %v", err)
		}
	}
	dir := t.TempDir()
	public := filepath.Join(dir, "public.json")
	if err := os.WriteFile(public, []byte("{}"), 0644); err != nil {
		t.Fatal(err)
	}
	paths := []string{filepath.Join(dir, "missing"), dir}
	if runtime.GOOS != "windows" {
		paths = append(paths, public)
	}
	for _, path := range paths {
		err := prepareOwnerManagement(context.Background(), &ownerManagementInvocation{file: path})
		var e *client.Error
		if !errors.As(err, &e) || e.Code != "invalid_management_input" {
			t.Fatalf("wrong local diagnostic for %s: %v", path, err)
		}
	}
}
func TestOwnerReviewGrantHelpAcceptsManageAlone(t *testing.T) {
	var out, err strings.Builder
	code := Run([]string{"credentials", "grant", "--help"}, nil, &out, &err)
	if code != ExitSuccess || !strings.Contains(out.String(), "| --permission manage") || !strings.Contains(out.String(), "manage implies read/write") {
		t.Fatal(code, out.String(), err.String())
	}
}

func TestCredentialHelpSaysWhatManageAllows(t *testing.T) {
	for _, operation := range []string{"grant", "add", "update", "revoke"} {
		var out, err strings.Builder
		code := Run([]string{"credentials", operation, "--help"}, nil, &out, &err)
		if code != ExitSuccess || strings.Contains(out.String(), "Project writer") {
			t.Fatalf("%s must say it needs a manager: %d %s %s", operation, code, out.String(), err.String())
		}
		if operation != "revoke" && !strings.Contains(out.String(), "Manage also lets it give others access, and archive or delete this project.") {
			t.Fatalf("%s doesn't say what manage allows: %s", operation, out.String())
		}
	}
}

func TestCredentialGrantParsesItsWorkerChoice(t *testing.T) {
	base := []string{"--token-sha256", strings.Repeat("a", 64), "--permission", "read", "--permission", "write", "--key", "k"}
	parse := func(extra ...string) (*ownerManagementInvocation, bool) {
		return parseOwnerManagement("credentials grant", append(append([]string{}, base...), extra...))
	}
	if in, ok := parse("--any-worker"); !ok || !in.grant.AnyWorker || in.grant.ConnectorWorkerID != "" {
		t.Fatal("--any-worker was not accepted")
	}
	if in, ok := parse("--connector-worker", "worker_one"); !ok || in.grant.AnyWorker || in.grant.ConnectorWorkerID != "worker_one" {
		t.Fatal("--connector-worker was not accepted")
	}
	// The service refuses this one, so the reader is told what to add.
	if _, ok := parse(); !ok {
		t.Fatal("a grant without a choice must reach the service")
	}
	for _, extra := range [][]string{{"--any-worker", "--any-worker"}, {"--any-worker", "--connector-worker", "worker_one"}, {"--any-worker=true"}} {
		if _, ok := parse(extra...); ok {
			t.Fatalf("accepted %v", extra)
		}
	}
}
