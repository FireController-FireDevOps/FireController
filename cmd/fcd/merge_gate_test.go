package main

import (
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/pem"
	"os"
	"path/filepath"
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
	project := func(n, installation string) string {
		return `{"project_id":"project_` + strings.Repeat(n, 32) + `","repository":"owner` + n + `/repo","repository_id":` + map[string]string{"a": "11", "b": "12"}[n] +
			installation + `,"default_branch":"main","native_checks":[{"context":"validate","app_id":15368}]}`
	}
	for _, tc := range []struct {
		name, top, projects string
		ok                  bool
	}{
		{"top-level only", `,"installation_id":7`, project("a", "") + "," + project("b", ""), true},
		{"one project overrides", `,"installation_id":7`, project("a", "") + "," + project("b", `,"installation_id":9`), true},
		{"every project has its own", "", project("a", `,"installation_id":8`) + "," + project("b", `,"installation_id":9`), true},
		{"a project has none", "", project("a", `,"installation_id":8`) + "," + project("b", ""), false},
		{"negative project installation", `,"installation_id":7`, project("a", `,"installation_id":-1`), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			configFile := filepath.Join(dir, "gate.json")
			body := `{"app_id":5` + tc.top + `,"private_key_file":"` + keyFile + `","projects":[` + tc.projects + `]}`
			if err := os.WriteFile(configFile, []byte(body), 0o600); err != nil {
				t.Fatal(err)
			}
			config, err := loadMergeGateConfig(configFile, t.TempDir())
			if (err == nil) != tc.ok || tc.ok && (config.publisher == nil || len(config.projects) != strings.Count(tc.projects, "project_id")) {
				t.Fatalf("ok=%v err=%v", tc.ok, err)
			}
		})
	}
}
