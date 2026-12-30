package client_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/client"
	"github.com/FireController-FireDevOps/FireController/internal/computers"
	"github.com/FireController-FireDevOps/FireController/internal/instancehealth"
	"github.com/FireController-FireDevOps/FireController/internal/reviewexec"
	"github.com/FireController-FireDevOps/FireController/internal/workstylemodel"
)

// The website and agents must get one stored answer: each client read is
// compared with the request the website sends to the same running service.
func TestAgentReadsMatchTheWebsite(t *testing.T) {
	f := newMutationFixture(t)
	ctx := t.Context()
	for _, ensure := range []func() error{
		func() error { return reviewexec.EnsureSchema(ctx, f.store) },
		func() error { return reviewexec.EnsureEvidenceSchema(ctx, f.store) },
		func() error { return reviewexec.EnsureAdjudicationSchema(ctx, f.store) },
		func() error { return instancehealth.EnsureSchema(ctx, f.store) },
	} {
		if err := ensure(); err != nil {
			t.Fatal(err)
		}
	}
	e, err := reviewexec.New(f.store, []reviewexec.Capability{{ID: "test-cli", Provider: "coderabbit", Account: "synthetic", Channels: []string{"cli"}}})
	if err != nil {
		t.Fatal(err)
	}
	r := httptest.NewRequest("POST", "/", nil)
	r.SetPathValue("project_id", f.project)
	r.Header.Set("Authorization", "Bearer "+f.admin)
	r.Header.Set("X-FC-Worker", f.sender)
	scope, err := f.store.AdminScope(r)
	if err != nil {
		t.Fatal(err)
	}
	zero := int64(0)
	if _, err = e.ConfigurePolicy(ctx, scope, "policy", reviewexec.PolicyConfiguration{ExpectedRevision: &zero, RequiredChannels: []string{"cli"}}); err != nil {
		t.Fatal(err)
	}
	if _, err = e.Configure(ctx, scope, "config", reviewexec.Configuration{ExpectedRevision: &zero, CapabilityID: "test-cli", Mode: "independent", Queue: []int64{2, 3}, Channels: []string{"cli"}}); err != nil {
		t.Fatal(err)
	}
	for _, pull := range []int64{2, 3} {
		if _, err = e.Enqueue(ctx, scope, "queue-"+string(rune('0'+pull)), reviewexec.Request{ExpectedConfigurationRevision: 1, PullNumber: pull, Channel: "cli", HeadSHA: strings.Repeat("a", 40)}); err != nil {
			t.Fatal(err)
		}
	}
	job := f.call(t, http.MethodPost, "/api/v1/projects/"+f.project+"/jobs", f.admin, f.sender, map[string]string{"title": "Quiet job"})["id"].(string)
	since := time.Now().UTC().Add(-time.Hour).Format(time.RFC3339Nano)
	if _, err = f.store.DB().Exec(`INSERT INTO instance_health_issues(id,kind,subject,severity,state,first_seen_at,last_seen_at,occurrences,detail,resolved_at,resolution_note,notified_at,reminders,last_reminder_at,last_push_at,clear_pushed_at) VALUES(?,?,?,?,?,?,?,1,?,'','','',0,'','','')`,
		"health_issue_"+strings.Repeat("a", 32), "job_quiet", f.project+"/"+job, "warning", "open", since, since, "No recent progress"); err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	mux.Handle("/", f.handler)
	e.Register(mux)
	instancehealth.Register(mux, f.store, nil)
	srv := httptest.NewServer(mux)
	defer srv.Close()
	c := f.newClient(t, f.admin, f.sender, srv.URL)

	website := func(path string, headers map[string]string) map[string]any {
		t.Helper()
		r, _ := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL+"/api/v1/projects/"+f.project+"/"+path, nil)
		r.Header.Set("Authorization", "Bearer "+f.admin)
		r.Header.Set("X-FC-Instance", f.store.InstanceID())
		for name, value := range headers {
			r.Header.Set(name, value)
		}
		response, err := http.DefaultClient.Do(r)
		if err != nil {
			t.Fatal(err)
		}
		defer response.Body.Close()
		var out map[string]any
		if err := json.NewDecoder(response.Body).Decode(&out); err != nil || response.StatusCode != http.StatusOK {
			t.Fatalf("%s: status %d, %v, %v", path, response.StatusCode, out, err)
		}
		delete(out, "evaluated_at")
		delete(out, "checked_at")
		return out
	}
	same := func(name string, agent any, err error, web map[string]any) {
		t.Helper()
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		raw, _ := json.Marshal(agent)
		var got map[string]any
		_ = json.Unmarshal(raw, &got)
		delete(got, "evaluated_at")
		delete(got, "checked_at")
		if !reflect.DeepEqual(got, web) {
			t.Errorf("%s differs\nagent:   %v\nwebsite: %v", name, got, web)
		}
	}

	next, err := c.NextReviews(ctx)
	same("next reviews", next, err, website("reviews/next", nil))
	if len(next.Channels) != 1 || next.Channels[0].Reason == "" {
		t.Errorf("next reviews give no reason: %+v", next)
	}
	progress, err := c.ReviewProgress(ctx, []int64{3, 2})
	same("review progress", progress, err, website("reviews/rounds/progress?pull_numbers=3,2&view=stages&include_activity_evidence=true&include_source_retry=true&include_reply_wait=true&include_queued_since=true&include_deployment_draining=true&include_hosted_cooldown=true&include_chat_limit=true&include_unreadable=true&include_confirmed_start=true&include_queue_place=true",
		map[string]string{"X-FC-Operation-Wait": "5", "X-FC-Review-Queue-Details": "v3", "X-FC-Review-Fix-Status": "v2"}))
	backup, err := c.BackupHealth(ctx)
	same("backup health", backup, err, website("backup-health", nil))
	stall := 12.5
	order, err := c.ReportComputer(ctx, computers.Report{Host: "desk", Answers: []computers.Answer{}, Reading: computers.Reading{Name: "WSL on desk", MemoryTotalMB: 8000, MemoryFreeMB: 1500, StallPercent: &stall,
		DiskTotalMB: 100, DiskFreeMB: 50, Users: []computers.User{{Program: "go", MemoryMB: 900}}, Groups: []computers.Group{{Name: "chats.service", MemoryMB: 10, LimitMB: 20}}}})
	if err != nil || order.State != computers.Tight {
		t.Fatalf("computer reading: %+v %v", order, err)
	}
	computerList, err := c.Computers(ctx)
	same("computers", computerList, err, website("health/computers", nil))
	changes, err := c.JobChanges(ctx, 0)
	same("what changed", changes, err, website("changes", nil))

	stuck, err := c.StuckWork(ctx)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(stuck.Items)
	var items any
	_ = json.Unmarshal(raw, &items)
	web := website("health/issues?stuck_work=true", nil)["stuck_work"]
	if len(stuck.Items) != 1 || stuck.Items[0].JobID != job || !reflect.DeepEqual(items, web) {
		t.Errorf("stuck work differs: agent %v, website %v", items, web)
	}

	renamed, err := c.RenameWorker(ctx, "rename-1", f.recipient, client.RenameWorkerRequest{ExpectedName: "Recipient", Name: "Reviewer"})
	if err != nil || renamed.Name != "Reviewer" {
		t.Fatalf("rename: %+v %v", renamed, err)
	}
	_, err = c.RenameWorker(ctx, "rename-2", f.recipient, client.RenameWorkerRequest{ExpectedName: "Recipient", Name: "Other"})
	checkError(t, err, "worker_name_changed")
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

func TestBackupHealthUsesBoundProjectRoute(t *testing.T) {
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v1/instance" {
			handshake(w)
			return
		}
		if r.URL.Path != "/api/v1/projects/project-one/backup-health" || r.Method != "GET" {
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
	reply := client.HealthIssueList{Visible: false, Issues: []client.HealthIssue{}, StuckWork: []client.StuckWork{item}}
	c := statusClient(t, "health/issues?stuck_work=true", &reply)
	got, err := c.StuckWork(t.Context())
	if err != nil || len(got.Items) != 1 || got.Items[0].ProjectID != "project-one" {
		t.Fatal(got, err)
	}
	reply.StuckWork = append(reply.StuckWork, other)
	if _, err := c.StuckWork(t.Context()); err == nil {
		t.Fatal("cross-project result was accepted")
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
