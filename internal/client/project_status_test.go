package client_test

import (
	"github.com/FireController-FireDevOps/FireController/internal/client"
	"github.com/FireController-FireDevOps/FireController/internal/workstylemodel"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strconv"
	"strings"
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

func TestWorkStyleViewBasisLength(t *testing.T) {
	for _, length := range []int{0, 63, 64, 65} {
		t.Run(strconv.Itoa(length), func(t *testing.T) {
			want := workstylemodel.View{
				Styles:  workstylemodel.Styles("main", "develop", []string{"cli", "hosted"}),
				Amounts: workstylemodel.Amounts(),
				Current: workstylemodel.Current{Style: workstylemodel.Simple, Amount: workstylemodel.Standard, Values: map[string]string{}},
				Basis:   strings.Repeat("a", length),
			}
			s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/api/v1/instance" {
					handshake(w)
					return
				}
				if r.URL.Path != "/api/v1/projects/project-one/work-style" || r.Method != "GET" {
					t.Error("unexpected work-style read route", r.URL, r.Method)
				}
				write(w, 200, want)
			}))
			defer s.Close()
			got, err := newClient(t, s).WorkStyle(t.Context(), "")
			if length != 64 {
				checkError(t, err, "invalid_response")
				if !reflect.DeepEqual(got, workstylemodel.View{}) {
					t.Fatal("invalid view returned populated output")
				}
				return
			}
			if err != nil || !reflect.DeepEqual(got, want) {
				t.Fatal("valid work-style view changed", err)
			}
		})
	}
}

func TestStuckWorkResolvesSavedHandleForReadOnly(t *testing.T) {
	const selected = "project-one"
	const canonical = "project_example"
	const path = "/api/v1/projects/" + selected
	item := client.StuckWork{ProjectID: canonical, Detail: "waiting", Since: "2026-12-24T10:30:00Z"}
	for _, available := range []bool{true, false} {
		s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/api/v1/instance" {
				handshake(w)
				return
			}
			if r.Method != "GET" || r.Header.Get("X-FC-Worker") != "worker-one" {
				t.Error("unexpected request", r.Method, r.URL)
			}
			switch r.URL.RequestURI() {
			case path:
				if !available {
					w.WriteHeader(http.StatusServiceUnavailable)
					return
				}
				write(w, 200, client.ProjectSummary{ID: canonical, Handle: selected})
			case path + "/health/issues?stuck_work=true":
				write(w, 200, client.HealthIssueList{Visible: true, Issues: []client.HealthIssue{}, StuckWork: []client.StuckWork{item}})
			default:
				t.Error("unexpected path", r.URL)
				w.WriteHeader(http.StatusNotFound)
			}
		}))
		t.Cleanup(s.Close)
		c := newClient(t, s)
		got, err := c.StuckWork(t.Context())
		if c.Identity().ProjectID != selected {
			t.Fatal("saved selector changed")
		}
		if available {
			if err != nil || got.ProjectID != canonical || !reflect.DeepEqual(got.Items, []client.StuckWork{item}) {
				t.Errorf("selected work missing: %+v, %v", got, err)
			}
		} else if err == nil || len(got.Items) != 0 {
			t.Errorf("lookup failure returned a list: %+v, %v", got, err)
		}
	}
}

func TestStuckWorkKeepsOnlyTheBoundProject(t *testing.T) {

	item := client.StuckWork{ProjectID: "project-one", PullNumber: 41, Detail: "stalled", Since: "2026-12-24T10:30:00Z"}
	other := item
	other.ProjectID = "project-two"
	reply := client.HealthIssueList{Visible: true, Issues: []client.HealthIssue{}, StuckWork: []client.StuckWork{other, item}}
	c := statusClient(t, "health/issues?stuck_work=true", &reply)
	got, err := c.StuckWork(t.Context())
	if err != nil || len(got.Items) != 1 || got.Items[0].ProjectID != "project-one" {
		t.Fatal(got, err)
	}
	if got.MayBeIncomplete {
		t.Fatal("short page marked incomplete")
	}
	reply.StuckWork = nil
	for range 50 {
		reply.StuckWork = append(reply.StuckWork, other)
	}
	got, err = c.StuckWork(t.Context())
	if err != nil || !got.MayBeIncomplete || len(got.Items) != 0 {
		t.Fatal("global limit hidden by project filter", got, err)
	}
	reply.StuckWork[0] = item
	got, err = c.StuckWork(t.Context())
	if err != nil || !got.MayBeIncomplete || len(got.Items) != 1 {
		t.Fatal("partial result lost its warning or matching row", got, err)
	}
	reply.Visible = false
	if _, err := c.StuckWork(t.Context()); err == nil {
		t.Fatal("invisible list was accepted")
	}

}

func statusClient(t *testing.T, suffix string, reply any) *client.Client {
	t.Helper()
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v1/instance" {
			handshake(w)
			return
		}
		if suffix == "health/issues?stuck_work=true" && r.URL.RequestURI() == "/api/v1/projects/project-one" {
			if r.Method != "GET" || r.Header.Get("X-FC-Worker") != "worker-one" {
				t.Error(r.Method, r.URL)
			}
			write(w, 200, client.ProjectSummary{ID: "project-one", Handle: "one"})
			return
		}
		if r.Method != "GET" || r.URL.RequestURI() != "/api/v1/projects/project-one/"+suffix || r.Header.Get("X-FC-Worker") != "worker-one" {
			t.Error(r.Method, r.URL)
		}
		write(w, 200, reply)
	}))
	t.Cleanup(s.Close)
	return newClient(t, s)
}

func TestRenameAcceptsStoredWorkerNames(t *testing.T) {
	r := client.RenameWorkerRequest{ExpectedName: "Team\tA", Name: "Renamed"}
	if err := client.ValidateRenameWorker(r); err != nil {
		t.Fatal(err)
	}
	if err := client.ValidateRenameWorker(client.RenameWorkerRequest{ExpectedName: r.Name, Name: r.ExpectedName}); err == nil {
		t.Fatal("new name validation weakened")
	}
	for _, old := range []string{"", " Team", "Team ", strings.Repeat("a", 201), "\xff"} {
		r.ExpectedName = old
		if client.ValidateRenameWorker(r) == nil {
			t.Fatalf("accepted invalid stored name %q", old)
		}
	}
}
