//go:build unix

package clientupdate

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestTrialOutputCaptureStopsExcessAndReapsChild(t *testing.T) {
	for _, tc := range []struct {
		name, shell string
		handshake   bool
	}{
		{"stdout", `while :; do printf '%4096s' x; done`, false},
		{"stderr", `while :; do printf '%4096s' x >&2; done`, false},
		{"handshake-line", `read -r request; while :; do printf '%4096s' x; done`, true},
		{"handshake-stderr", `read -r request; while :; do printf '%4096s' x >&2; done`, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pidFile := filepath.Join(t.TempDir(), "child")
			script := `printf '%s' "$$" > "$1"; ` + tc.shell
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			args := []string{"-c", script, "trial", pidFile}
			var err error
			if tc.handshake {
				err = tryHandshake(ctx, "sh", args)
			} else {
				err = trialJSON(ctx, &struct{}{}, "sh", args...)
			}
			if !errors.Is(err, errTrialOutputLimit) || ctx.Err() != nil {
				t.Fatalf("overflow did not stop within the parent deadline: %v (%v)", err, ctx.Err())
			}
			raw, err := os.ReadFile(pidFile)
			if err != nil {
				t.Fatal(err)
			}
			pid, err := strconv.Atoi(string(raw))
			if err != nil {
				t.Fatal(err)
			}
			if err := syscall.Kill(pid, 0); !errors.Is(err, syscall.ESRCH) {
				t.Fatalf("candidate process was not reaped: pid=%d err=%v", pid, err)
			}
		})
	}
}

func TestTrialOutputCapturePreservesSmallReplyAndParentCancellation(t *testing.T) {
	var result struct {
		Verified bool `json:"verified"`
	}
	if err := trialJSON(t.Context(), &result, "sh", "-c", `printf '{"verified":true}'`); err != nil || !result.Verified {
		t.Fatal(result, err)
	}
	reply := `read -r request; printf '%s\n' '{"jsonrpc":"2.0","id":1,"result":{"protocolVersion":"2025-06-18","capabilities":{},"serverInfo":{"name":"fixture"}}}'`
	if err := tryHandshake(t.Context(), "sh", []string{"-c", reply}); err != nil {
		t.Fatal(err)
	}
	if err := trialJSON(t.Context(), &result, "sh", "-c", `printf 'failure detail' >&2; exit 7`); err == nil || !strings.Contains(err.Error(), "failure detail") {
		t.Fatal("ordinary failure diagnostic lost", err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := trialJSON(ctx, &result, "sh", "-c", "exit 0"); !errors.Is(err, context.Canceled) {
		t.Fatal("parent cancellation lost", err)
	}
}
