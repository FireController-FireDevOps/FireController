package core

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestDatabaseFileURIPreservesPathWithoutAuthority(t *testing.T) {
	for _, test := range []struct {
		path string
		want string
	}{
		{"/private/controller/firecontroller.sqlite", "file:///private/controller/firecontroller.sqlite"},
		{"C:/Users/operator/controller/firecontroller.sqlite", "file:///C:/Users/operator/controller/firecontroller.sqlite"},
		{"D:/private files/controller#1%/firecontroller.sqlite", "file:///D:/private%20files/controller%231%25/firecontroller.sqlite"},
		{"/private/controller?scope=other/firecontroller.sqlite", "file:///private/controller%3Fscope=other/firecontroller.sqlite"},
	} {
		t.Run(test.path, func(t *testing.T) {
			uri := databaseURL(test.path)
			if uri.String() != test.want || uri.Host != "" || uri.RawQuery != "" || uri.Fragment != "" {
				t.Fatalf("database path changed URI meaning: %s", uri.String())
			}
		})
	}
}

// A valid operator-provisioned token works through the ordinary bearer path.
// Changing the file later is not credential rotation.
func TestBootstrapProvisionedBearerSurvivesReopen(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "private")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	const original = "synthetic-bootstrap-administrator-1234567"
	replacement := strings.Repeat("a", 40)
	path := filepath.Join(dir, "bootstrap-admin.token")
	if err := os.WriteFile(path, []byte(original+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	check := func() {
		t.Helper()
		s, err := Open(t.Context(), dir)
		if err != nil {
			t.Fatal(err)
		}
		defer s.Close()
		req := httptest.NewRequest(http.MethodGet, "/api/v1/instance", nil)
		req.Header.Set("Authorization", "Bearer "+original)
		if _, err := s.AdminScope(req); err != nil {
			t.Fatal("provisioned bootstrap bearer was not accepted", err)
		}
		req.Header.Set("Authorization", "Bearer "+replacement)
		_, err = s.AdminScope(req)
		receiptCode(t, err, "unauthorized")
	}
	check()
	if err := os.WriteFile(path, []byte(replacement+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	check()
}

func TestBootstrapRefusesHTTPControlBytesAndAllowsCorrectedRetry(t *testing.T) {
	for _, tc := range []struct {
		name string
		b    byte
	}{{"NUL", 0}, {"VT", 0x0b}, {"DEL", 0x7f}} {
		t.Run(tc.name, func(t *testing.T) {
			dir := filepath.Join(t.TempDir(), "private")
			if err := os.Mkdir(dir, 0700); err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(dir, "bootstrap-admin.token")
			const good = "synthetic-bootstrap-administrator-1234567"
			invalid := good[:16] + string(tc.b) + good[16:]
			if err := os.WriteFile(path, []byte(invalid+"\n"), 0600); err != nil {
				t.Fatal(err)
			}
			s, err := Open(t.Context(), dir)
			if s != nil {
				s.Close()
			}
			receiptCode(t, err, "bootstrap_failed")
			if err := os.WriteFile(path, []byte(good+"\n"), 0600); err != nil {
				t.Fatal(err)
			}
			s, err = Open(t.Context(), dir)
			if err != nil {
				t.Fatal("corrected bootstrap could not initialize the same store", err)
			}
			defer s.Close()
			req := httptest.NewRequest(http.MethodGet, "/api/v1/instance", nil)
			req.Header.Set("Authorization", "Bearer "+good)
			if _, err := s.AdminScope(req); err != nil {
				t.Fatal("corrected bootstrap bearer did not get initialized", err)
			}
		})
	}
}
