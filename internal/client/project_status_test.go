package client_test

import (
	"github.com/FireController-FireDevOps/FireController/internal/client"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestBackupHealthUsesBoundProjectRoute(t *testing.T) {
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v1/instance" {
			handshake(w)
			return
		}
		if r.URL.Path != "/api/v1/projects/project-one/health/backups" || r.Method != "GET" {
			t.Error(r.URL, r.Method)
		}
		write(w, 200, client.BackupHealth{Version: 1, CheckedAt: "2026-12-13T10:00:00Z", Local: client.BackupHealthRow{State: "unknown"}, Offsite: []client.BackupHealthRow{{State: "healthy", LastTransferAt: "2026-12-13T09:00:00Z"}}})
	}))
	defer s.Close()
	b, err := newClient(t, s).BackupHealth(t.Context())
	if err != nil || len(b.Offsite) != 1 || b.Offsite[0].LastTransferAt == "" {
		t.Fatal(b, err)
	}
}
