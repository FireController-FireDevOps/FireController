package main

import (
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// Each project may name the App's installation on the account that owns its
// repository; a project without one uses the top-level installation.
func TestMergeGateConfigInstallationPerProject(t *testing.T) {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	keyFile := filepath.Join(dir, "gate.pem")
	keyPEM := pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)})
	if err := os.WriteFile(keyFile, keyPEM, 0o600); err != nil {
		t.Fatal(err)
	}
	keyPath, err := json.Marshal(keyFile)
	if err != nil {
		t.Fatal(err)
	}
	project := func(n, installation string) string {
		return `{"project_id":"project_` + strings.Repeat(n, 32) + `","repository":"owner` + n + `/repo","repository_id":` + map[string]string{"a": "11", "b": "12"}[n] +
			installation + `,"default_branch":"main","native_checks":[{"context":"validate","app_id":15368}]}`
	}
	for _, tc := range []struct {
		name, top, projects string
		installations       []int64 // per project; nil when refused
	}{
		{"top-level only", `,"installation_id":7`, project("a", "") + "," + project("b", ""), []int64{7, 7}},
		{"one project overrides", `,"installation_id":7`, project("a", "") + "," + project("b", `,"installation_id":9`), []int64{7, 9}},
		{"every project has its own", "", project("a", `,"installation_id":8`) + "," + project("b", `,"installation_id":9`), []int64{8, 9}},
		{"a project has none", "", project("a", `,"installation_id":8`) + "," + project("b", ""), nil},
		{"negative project installation", `,"installation_id":7`, project("a", `,"installation_id":-1`), nil},
		{"a check without its App", `,"installation_id":7`, strings.Replace(project("a", ""), `,"app_id":15368`, "", 1), nil},
		{"a check from any App", `,"installation_id":7`, strings.Replace(project("a", ""), "15368", "0", 1), []int64{7}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			configFile := filepath.Join(dir, "gate.json")
			body := `{"app_id":5` + tc.top + `,"private_key_file":` + string(keyPath) + `,"projects":[` + tc.projects + `]}`
			if err := os.WriteFile(configFile, []byte(body), 0o600); err != nil {
				t.Fatal(err)
			}
			config, err := loadMergeGateConfig(configFile, t.TempDir())
			var got []int64
			for _, p := range config.projects {
				got = append(got, p.installation)
			}
			if (err == nil) != (tc.installations != nil) || err == nil && config.publisher == nil || !slices.Equal(got, tc.installations) {
				t.Fatalf("installations=%v want %v, err=%v", got, tc.installations, err)
			}
		})
	}
}
