package client_test

import (
	"github.com/FireController-FireDevOps/FireController/internal/client"
	"net/http"
	"net/http/httptest"
	"reflect"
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

func TestBackupHealthValidatesAllRows(t *testing.T) {
	const at = "2026-12-13T10:00:00Z"
	known := client.BackupHealthRow{
		State: "healthy", Label: "fixture", LastSuccessAt: at,
		LastAttemptAt: at, LastTransferAt: at,
	}
	unknown := client.BackupHealthRow{State: "unknown", Reason: "fixture_unavailable"}

	for _, location := range []string{"local", "offsite", "restore"} {
		for _, tc := range []struct {
			name    string
			corrupt func(*client.BackupHealthRow)
		}{
			{"state", func(row *client.BackupHealthRow) { row.State = "" }},
			{"last success", func(row *client.BackupHealthRow) { row.LastSuccessAt = "not-a-time" }},
			{"last attempt", func(row *client.BackupHealthRow) { row.LastAttemptAt = "not-a-time" }},
			{"last transfer", func(row *client.BackupHealthRow) { row.LastTransferAt = "not-a-time" }},
		} {
			t.Run(location+"/"+tc.name, func(t *testing.T) {
				bad := known
				tc.corrupt(&bad)
				out := client.BackupHealth{Version: 1, CheckedAt: at, Local: unknown,
					Offsite: []client.BackupHealthRow{known, unknown}, Restore: &unknown}
				switch location {
				case "local":
					out.Local = bad
				case "offsite":
					// The invalid second item must not be hidden by a good first item.
					out.Offsite[1] = bad
				case "restore":
					out.Restore = &bad
				}
				s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					if r.URL.Path == "/api/v1/instance" {
						handshake(w)
						return
					}
					write(w, 200, out)
				}))
				defer s.Close()
				got, err := newClient(t, s).BackupHealth(t.Context())
				checkError(t, err, "invalid_response")
				if !reflect.DeepEqual(got, client.BackupHealth{}) {
					t.Fatalf("invalid response returned populated backup health: %+v", got)
				}
			})
		}
	}

	for _, tc := range []struct {
		name string
		out  client.BackupHealth
	}{
		{"optional values absent", client.BackupHealth{Version: 1, CheckedAt: at, Local: unknown,
			Offsite: []client.BackupHealthRow{}}},
		{"mixed retained rows", client.BackupHealth{Version: 1, CheckedAt: at, Local: known,
			Offsite: []client.BackupHealthRow{known, unknown}, Restore: &unknown}},
		{"retained restore", client.BackupHealth{Version: 1, CheckedAt: at, Local: unknown,
			Offsite: []client.BackupHealthRow{unknown}, Restore: &known}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/api/v1/instance" {
					handshake(w)
					return
				}
				write(w, 200, tc.out)
			}))
			defer s.Close()
			got, err := newClient(t, s).BackupHealth(t.Context())
			if err != nil || !reflect.DeepEqual(got, tc.out) {
				t.Fatalf("backup health = %+v, %v, want %+v", got, err, tc.out)
			}
		})
	}
}
