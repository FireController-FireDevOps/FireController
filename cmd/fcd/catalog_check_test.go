package main

import (
	"bytes"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

type catalogCheckFailedWriter struct{ short bool }

func (w catalogCheckFailedWriter) Write(p []byte) (int, error) {
	if w.short {
		return len(p) - 1, nil
	}
	return 0, errors.New("private output failure")
}

func TestCatalogCheckOutput(t *testing.T) {
	path := filepath.Join(t.TempDir(), "catalog.json")
	if err := os.WriteFile(path, []byte(`{"version":1,"capabilities":[]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	args := []string{"--review-catalog", path}
	for _, mode := range []string{"success", "error", "short"} {
		t.Run(mode, func(t *testing.T) {
			var output, diagnostics bytes.Buffer
			var stdout io.Writer = &output
			if mode != "success" {
				stdout = catalogCheckFailedWriter{short: mode == "short"}
			}
			code := runCatalogCheckCommand(t.Context(), args, stdout, &diagnostics)
			if mode == "success" {
				if code != 0 || output.String() != `{"catalog":"valid"}`+"\n" || diagnostics.Len() != 0 {
					t.Fatalf("unexpected success result: code=%d output=%q diagnostics=%q", code, output.String(), diagnostics.String())
				}
				return
			}
			if code != 3 || !strings.Contains(diagnostics.String(), `"code":"output_failed"`) ||
				strings.Contains(diagnostics.String(), "private output failure") || strings.Contains(diagnostics.String(), path) {
				t.Fatalf("output failure not safely reported: code=%d diagnostics=%q", code, diagnostics.String())
			}
		})
	}
}

func TestCatalogCheckMatchesDaemonValidation(t *testing.T) {
	path, _ := privateTestCatalog(t, []string{"cli"})
	var stdout, stderr bytes.Buffer
	if code := run(t.Context(), []string{"catalog-check", "--review-catalog", path}, &stdout, &stderr); code != 0 || stdout.String() != "{\"catalog\":\"valid\"}\n" {
		t.Fatalf("valid catalog: code %d stdout %q diagnostics %q", code, stdout.String(), stderr.String())
	}
	invalid := filepath.Join(t.TempDir(), "broken.json")
	if err := os.WriteFile(invalid, []byte(`{"PRIVATE_FIXTURE_SECRET":"unusable"}`), 0600); err != nil {
		t.Fatal(err)
	}
	stdout.Reset()
	stderr.Reset()
	if code := run(t.Context(), []string{"catalog-check", "--review-catalog", invalid}, &stdout, &stderr); code != 1 || stdout.Len() != 0 || strings.Contains(stderr.String(), "PRIVATE_FIXTURE_SECRET") {
		t.Fatalf("invalid catalog: code %d stdout %q diagnostics %q", code, stdout.String(), stderr.String())
	}
}
