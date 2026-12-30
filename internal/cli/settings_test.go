package cli_test

import (
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/FireController-FireDevOps/FireController/internal/cli"
	"github.com/FireController-FireDevOps/FireController/internal/client"
	"github.com/FireController-FireDevOps/FireController/internal/settingsmodel"
)

func TestSettingsCLIRequiresRevisionAndKey(t *testing.T) {
	f := setupServiceFixture(t)
	project := f.project(t, "settings-cli")
	worker := f.worker(t, project, "Operator")
	service := httptest.NewServer(f.handler)
	defer service.Close()
	path := mutationProfiles(t, f, service.URL, map[string][2]string{"chosen": {project, worker}})
	key := settingsmodel.AutoRestack
	for _, args := range [][]string{
		{"settings", "set", key, "off", "--key", "off"},
		{"settings", "set", key, "off", "--expect-revision", "0"},
	} {
		if code, _, _ := mutationInvoke(t, path, "chosen", args...); code != cli.ExitUsage {
			t.Fatal("accepted incomplete setting write", args, code)
		}
	}
	code, out, stderr := mutationInvoke(t, path, "chosen", "settings", "set", key, "off", "--expect-revision", "0", "--key", "off")
	var receipt client.SettingReceipt
	if code != cli.ExitSuccess || json.Unmarshal([]byte(out), &receipt) != nil || receipt.Scope != "instance" || receipt.Revision != 1 {
		t.Fatal(code, out, stderr)
	}
	code, out, stderr = mutationInvoke(t, path, "chosen", "settings", "get", key)
	var detail settingsmodel.Detail
	if code != cli.ExitSuccess || json.Unmarshal([]byte(out), &detail) != nil || detail.Value != "off" || detail.Instance.Revision != 1 {
		t.Fatal(code, out, stderr)
	}
	code, out, stderr = mutationInvoke(t, path, "chosen", "settings", "reset", key, "--expect-revision", "1", "--key", "reset")
	if code != cli.ExitSuccess || json.Unmarshal([]byte(out), &receipt) != nil || receipt.Revision != 2 {
		t.Fatal(code, out, stderr)
	}
	code, out, stderr = mutationInvoke(t, path, "chosen", "settings", "history", key)
	var history client.Page[client.SettingRevision]
	if code != cli.ExitSuccess || json.Unmarshal([]byte(out), &history) != nil || len(history.Items) != 2 || history.Items[0].Set {
		t.Fatal(code, out, stderr)
	}
	code, out, stderr = mutationInvoke(t, path, "chosen", "doctor")
	if code != cli.ExitSuccess || strings.Contains(out, key) {
		t.Fatal(code, stderr, "doctor returned typed setting")
	}
}
