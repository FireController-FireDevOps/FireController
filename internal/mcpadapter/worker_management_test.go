package mcpadapter_test

import (
	"bytes"
	"encoding/json"
	"github.com/FireController-FireDevOps/FireController/internal/cli"
	"github.com/FireController-FireDevOps/FireController/internal/client"
	"github.com/FireController-FireDevOps/FireController/internal/profile"
	"net/http/httptest"
	"testing"
)

func TestWorkerManagementSDKAndCLI(t *testing.T) {
	f := mutationFixture(t)
	service := httptest.NewServer(f.handler)
	defer service.Close()
	binding := profile.Context{Profile: "writer", ServerURL: service.URL, InstanceID: f.store.InstanceID(), ProjectID: f.project, WorkerID: f.sender}
	path := profiles(t, map[string]profile.Context{"writer": binding}, f.credential)
	sdk := reviewControlsStdio(t, path, "writer")
	var page client.Page[client.Worker]
	decodeResult(t, call(t, sdk, "workers_list", map[string]any{"view": "management"}), &page)
	if len(page.Items) < 2 || page.Items[0].Management == nil {
		t.Fatal(page)
	}
	for _, raw := range []string{`{"view":"bad"}`, `{"view":""}`, `{"view":null}`, `{"view":"free","include_retired":true}`} {
		diagnosticResult(t, call(t, sdk, "workers_list", json.RawMessage(raw)), "invalid_arguments", false)
	}
	var out, diag bytes.Buffer
	base := []string{"--profiles-file", path, "--profile", "writer", "workers", "list", "--view", "free"}
	if code := cli.RunContext(t.Context(), base, nil, &out, &diag); code != cli.ExitSuccess || json.Unmarshal(out.Bytes(), &page) != nil || len(page.Items) == 0 || page.Items[0].Management.Group != "free" {
		t.Fatal(code, out.String(), diag.String())
	}
	if code := cli.RunContext(t.Context(), append(base, "--include-retired"), nil, &out, &diag); code != cli.ExitUsage {
		t.Fatal(code)
	}
}
