package cli

import (
	"bytes"
	"encoding/json"
	"path/filepath"
	"testing"

	"github.com/FireController-FireDevOps/FireController/internal/clientupdate"
)

func TestClientsStatusThroughRunContextWithoutProfile(t *testing.T) {
	root := filepath.Join(t.TempDir(), "clients")
	var out, diagnostic bytes.Buffer
	code := RunContext(t.Context(), []string{"clients", "status", "--root", root}, nil, &out, &diagnostic)
	if code != ExitSuccess {
		t.Fatalf("code=%d out=%s diagnostic=%s", code, &out, &diagnostic)
	}
	var status clientupdate.Status
	if err := json.Unmarshal(out.Bytes(), &status); err != nil || status.Root != root || status.AutoUpdate {
		t.Fatalf("status=%+v err=%v", status, err)
	}
}
