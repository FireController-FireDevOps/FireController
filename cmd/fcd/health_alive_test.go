package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestHeartbeatConfigurationRequiresPublicReadinessOrigin(t *testing.T) {
	root := t.TempDir()
	push := filepath.Join(root, "health-push.url")
	for path, value := range map[string]string{
		push:                                    "https://127.0.0.1:1/private-topic\n",
		filepath.Join(root, "health-alive.url"): "https://127.0.0.1:1/private-ping\n",
	} {
		if err := os.WriteFile(path, []byte(value), 0600); err != nil {
			t.Fatal(err)
		}
	}
	// A missing public readiness origin must reject optional heartbeat
	// configuration before the daemon activates, without leaking either URL.
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	var out, diagnostics bytes.Buffer
	code := run(ctx, []string{"--data-dir", filepath.Join(root, "state"),
		"--listen", "127.0.0.1:0", "--health-push-url-file", push}, &out, &diagnostics)
	if code != 2 || out.Len() != 0 || !strings.Contains(diagnostics.String(), "configuration_invalid") ||
		!strings.Contains(diagnostics.String(), "--remote-mcp-origin") ||
		strings.Contains(diagnostics.String(), "private-ping") || strings.Contains(diagnostics.String(), "private-topic") {
		t.Fatalf("missing public readiness origin: exit=%d stdout=%q diagnostics=%q", code, out.String(), diagnostics.String())
	}
}
