package instancehealth_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/backuphealth"
	"github.com/FireController-FireDevOps/FireController/internal/core"
	"github.com/FireController-FireDevOps/FireController/internal/fixturestore"
	"github.com/FireController-FireDevOps/FireController/internal/inbox"
	"github.com/FireController-FireDevOps/FireController/internal/instancehealth"
	"github.com/FireController-FireDevOps/FireController/internal/reviewexec"
	"github.com/FireController-FireDevOps/FireController/internal/reviews"
	"github.com/FireController-FireDevOps/FireController/internal/server"
)

type fixture struct {
	t                  *testing.T
	dir                string
	store              *core.Store
	mux                *http.ServeMux
	admin              string
	home, other        string
	operator, observer string
}

func (f *fixture) do(method, path, token, worker string, body any) *httptest.ResponseRecorder {
	f.t.Helper()
	return f.doKey(method, path, token, worker, core.NewID("test"), body)
}

func (f *fixture) doKey(method, path, token, worker, key string, body any) *httptest.ResponseRecorder {
	f.t.Helper()
	var data []byte
	if body != nil {
		data, _ = json.Marshal(body)
	}
	r := httptest.NewRequest(method, path, bytes.NewReader(data))
	r.Header.Set("Authorization", "Bearer "+token)
	if worker != "" {
		r.Header.Set("X-FC-Worker", worker)
	}
	if method != http.MethodGet {
		r.Header.Set("Idempotency-Key", key)
		r.Header.Set("Content-Type", "application/json")
	}
	w := httptest.NewRecorder()
	f.mux.ServeHTTP(w, r)
	return w
}

func (f *fixture) create(path string, body any) string {
	f.t.Helper()
	w := f.do(http.MethodPost, path, f.admin, "", body)
	var out struct {
		ID string `json:"id"`
	}
	if (w.Code != http.StatusOK && w.Code != http.StatusCreated) || json.Unmarshal(w.Body.Bytes(), &out) != nil || out.ID == "" {
		f.t.Fatal(w.Code, w.Body.String())
	}
	return out.ID
}

func (f *fixture) grant(project, token string, permissions ...string) string {
	sum := sha256.Sum256([]byte(token))
	return f.create("/api/v1/projects/"+project+"/credentials", map[string]any{"token_sha256": hex.EncodeToString(sum[:]), "any_worker": slices.Contains(permissions, "write") && !slices.Contains(permissions, "manage"), "permissions": permissions})
}

func (f *fixture) grantConnector(worker, token string, permissions ...string) {
	f.t.Helper()
	id := f.grant(f.home, token, permissions...)
	if err := f.store.BackgroundWrite(f.t.Context(), func(ctx context.Context, tx *sql.Tx) error {
		return core.BindConnectorCredential(ctx, tx, id, f.home, worker)
	}); err != nil {
		f.t.Fatal(err)
	}
}

func setup(t *testing.T) *fixture {
	f := &fixture{t: t, dir: t.TempDir()}
	f.store = fixturestore.Open(t, filepath.Join(f.dir, "data"), "instancehealth", reviews.EnsureSchema, reviewexec.EnsureSchema, inbox.EnsureSchema, instancehealth.EnsureSchema)
	raw, err := os.ReadFile(filepath.Join(f.dir, "data", "bootstrap-admin.token"))
	if err != nil {
		t.Fatal(err)
	}
	f.admin = strings.TrimSpace(string(raw))
	repo := int64(100)
	f.mux = server.New(f.store, server.WithRepositoryResolver(func(_ context.Context, name string) (server.RepositoryIdentity, error) {
		repo++
		return server.RepositoryIdentity{ID: repo, FullName: name}, nil
	}))
	inbox.Register(f.mux, f.store)
	instancehealth.Register(f.mux, f.store, nil)
	f.home = f.create("/api/v1/projects", map[string]any{"name": "Home", "repository": "example/home"})
	f.other = f.create("/api/v1/projects", map[string]any{"name": "Other", "repository": "example/other"})
	f.operator = f.create("/api/v1/projects/"+f.home+"/workers", map[string]any{"name": "Operator"})
	f.observer = f.create("/api/v1/projects/"+f.home+"/workers", map[string]any{"name": "Observer"})
	return f
}

func issues(t *testing.T, store *core.Store) map[string]instancehealth.Issue {
	t.Helper()
	rows, err := store.DB().Query(`SELECT id,kind,subject,severity,state,notified_at,reminders,last_push_at,occurrences FROM instance_health_issues`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	out := map[string]instancehealth.Issue{}
	for rows.Next() {
		var i instancehealth.Issue
		if err = rows.Scan(&i.ID, &i.Kind, &i.Subject, &i.Severity, &i.State, &i.NotifiedAt, &i.Reminders, &i.LastPushAt, &i.Occurrences); err != nil {
			t.Fatal(err)
		}
		out[i.Name()+"/"+i.State] = i
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

func pending(t *testing.T, store *core.Store, worker string) []string {
	t.Helper()
	rows, err := store.DB().Query(`SELECT m.body FROM inbox_messages m JOIN inbox_recipient_state s ON s.project_id=m.project_id AND s.message_id=m.id
 WHERE m.recipient_worker_id=? AND s.acknowledged=0 ORDER BY m.sequence`, worker)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var body string
		if err = rows.Scan(&body); err != nil {
			t.Fatal(err)
		}
		out = append(out, body)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

// TestInstanceHealthLifecycle covers detection, operator notices, reminders,
// crash records, pushes with retry and visibility.
func TestInstanceHealthLifecycle(t *testing.T) {
	f := setup(t)
	manager, outsider := "synthetic-home-manager-token", "synthetic-other-manager-token"
	f.grant(f.home, manager, "read", "write", "manage")
	f.grant(f.other, outsider, "read", "write", "manage")
	base := "/api/v1/projects/" + f.home + "/health"
	settings := map[string]any{"operations_home_project_id": f.home, "operators": []string{f.operator}}
	if w := f.do(http.MethodPut, base+"/settings", manager, "", settings); w.Code != http.StatusForbidden {
		t.Fatal("project manager changed instance settings", w.Code, w.Body.String())
	}
	if w := f.do(http.MethodPut, base+"/settings", f.admin, "", settings); w.Code != http.StatusOK {
		t.Fatal(w.Code, w.Body.String())
	}

	now := time.Date(2026, 12, 4, 0, 0, 0, 0, time.UTC)
	clock := func() time.Time { return now }
	cgroup := t.TempDir()
	for name, value := range map[string]string{"memory.max": "1000", "memory.current": "900", "memory.stat": "anon 800\ninactive_file 10\n"} {
		if err := os.WriteFile(filepath.Join(cgroup, name), []byte(value), 0600); err != nil {
			t.Fatal(err)
		}
	}
	backupState := "held"
	var pushes, failNext atomic.Int32
	var lastTitle atomic.Value
	receiver := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if failNext.Add(-1) >= 0 {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		pushes.Add(1)
		lastTitle.Store(r.Header.Get("Title") + "|" + r.Header.Get("Priority"))
	}))
	defer receiver.Close()
	// This lifecycle test is independent of the host volume's disk pressure.
	monitor := func() *instancehealth.Monitor {
		return instancehealth.New(f.store, instancehealth.Config{DataDir: filepath.Join(f.dir, "unavailable-disk-sample"), CgroupDir: cgroup, LocalBackup: func(context.Context, *sql.Tx) (backuphealth.LocalRecord, error) {
			record := backuphealth.LocalRecord{Configured: true, State: backupState, Interval: time.Hour, Timeout: time.Minute}
			switch backupState {
			case "running":
				record.LastAttemptAt, record.AttemptInstance = now.Format(time.RFC3339Nano), f.store.InstanceID()
			case "healthy":
				record.LastSnapshotAt, record.SuccessInstance = now.Format(time.RFC3339Nano), f.store.InstanceID()
			}
			return record, nil
		}, Pusher: instancehealth.NewPusher(receiver.URL, receiver.Client()), Now: clock})
	}

	// A boot that never shut down cleanly is reported by its successor.
	if _, err := instancehealth.RecordBoot(t.Context(), f.store, now.Add(-time.Minute), instancehealth.BootBackups); err != nil {
		t.Fatal(err)
	}
	boot, err := instancehealth.RecordBoot(t.Context(), f.store, now, instancehealth.BootService)
	if err != nil {
		t.Fatal(err)
	}
	if err := boot.ReportPrevious(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := boot.CleanShutdown(t.Context(), now); err != nil {
		t.Fatal(err)
	}
	if got := issues(t, f.store)["unclean_restart/open"]; got.Severity != "warning" || got.NotifiedAt != "" {
		t.Fatal("unclean restart should open before the notice pass", got)
	}

	m := monitor()
	// An unresolved local backup warning escalates after a day, even with
	// an ordinary retry running, and drives the urgent notification lifecycle.
	if err := m.Check(t.Context()); err != nil {
		t.Fatal(err)
	}
	if got := issues(t, f.store)["unclean_restart/open"]; got.NotifiedAt == "" {
		t.Fatal("monitor did not deliver the recorded restart notice", got)
	}
	now = now.Add(25 * time.Hour)
	backupState = "running"
	failNext.Store(1)
	if err := m.Check(t.Context()); err == nil {
		t.Fatal("failed push was not reported")
	}
	got := issues(t, f.store)
	if p := got["backup_local/open"]; p.Severity != "critical" || p.LastPushAt != "" {
		t.Fatal("critical local backup or push retry state wrong", p)
	}
	backupEpisodeID := got["backup_local/open"].ID
	if backupEpisodeID == "" {
		t.Fatal("critical backup episode has no retained ID")
	}
	if _, open := got["memory_high/open"]; open {
		t.Fatal("memory warned before three high checks")
	}
	if err := m.Check(t.Context()); err != nil || pushes.Load() != 1 || issues(t, f.store)["backup_local/open"].LastPushAt == "" {
		t.Fatal("push was not retried on the next check", err, pushes.Load())
	}
	if want := "FireController critical: backup_local (" + backupEpisodeID + ")|urgent"; lastTitle.Load() != want {
		t.Fatalf("urgent push title = %v, want %q", lastTitle.Load(), want)
	}
	if err := m.Check(t.Context()); err != nil || pushes.Load() != 1 || issues(t, f.store)["backup_local/open"].Severity != "critical" {
		t.Fatal("running retry should keep the critical issue and avoid a second push", err, pushes.Load())
	}
	if _, open := issues(t, f.store)["memory_high/open"]; !open {
		t.Fatal("memory not warned after three high checks")
	}
	if n := len(pending(t, f.store, f.operator)); n != 4 || len(pending(t, f.store, f.observer)) != 0 {
		t.Fatal("operator notices wrong", pending(t, f.store, f.operator))
	}

	// The next healthy local backup resolves the issue and sends a clear
	// push. The open memory issue gets a reminder after 24 hours.
	now = now.Add(25 * time.Hour)
	backupState = "healthy"
	if err := m.Check(t.Context()); err != nil {
		t.Fatal(err)
	}
	got = issues(t, f.store)
	if got["backup_local/resolved"].State != "resolved" || got["unclean_restart/resolved"].State != "resolved" || got["memory_high/open"].Reminders != 1 {
		t.Fatal("resolve or reminder wrong", got)
	}
	if got["backup_local/resolved"].ID != backupEpisodeID || pushes.Load() != 2 || lastTitle.Load() != "FireController cleared: backup_local ("+backupEpisodeID+")|default" {
		t.Fatal("clear push wrong", pushes.Load(), lastTitle.Load())
	}
	bodies := strings.Join(pending(t, f.store, f.operator), "\n")
	if strings.Contains(bodies, "health resolved") || !strings.Contains(bodies, "reminder 1 of 3") {
		t.Fatal("unexpected resolution or reminder notice", bodies)
	}

	// Connection authority, project management and instance administration
	// each apply on the project's authorized snapshot.
	operatorToken, observerToken, projectReader := "synthetic-operator-connector", "synthetic-observer-connector", "synthetic-home-reader"
	f.grantConnector(f.operator, operatorToken, "read", "write")
	f.grantConnector(f.observer, observerToken, "read")
	f.grant(f.home, projectReader, "read")
	for _, c := range []struct {
		path, token, worker string
		visible             bool
	}{
		{base + "/issues?state=all", f.admin, "", true},
		{base + "/issues", manager, "", true},
		{base + "/issues", operatorToken, f.operator, true},
		{base + "/issues", observerToken, f.observer, false},
		{base + "/issues", projectReader, f.operator, false},
		{"/api/v1/projects/" + f.other + "/health/issues", outsider, "", false},
		{"/api/v1/projects/" + f.other + "/health/issues", f.admin, "", true},
	} {
		w := f.do(http.MethodGet, c.path, c.token, c.worker, nil)
		var list instancehealth.IssueList
		if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &list) != nil || list.Visible != c.visible ||
			c.visible && len(list.Issues) == 0 || !c.visible && (len(list.Issues) != 0 || list.OperationsHomeProjectID != "") {
			t.Fatalf("list visibility for %q = %d %s, want visible=%t", c.token, w.Code, w.Body.String(), c.visible)
		}
	}

	var list instancehealth.IssueList
	if w := f.do(http.MethodGet, base+"/issues", manager, "", nil); json.Unmarshal(w.Body.Bytes(), &list) != nil || list.OperationsHomeProjectID != f.home || len(list.Issues) != 1 || list.Issues[0].Kind != "memory_high" {
		t.Fatal("open list wrong", w.Body.String())
	}
	resolve := base + "/issues/" + list.Issues[0].ID + "/resolve"
	note, key := map[string]string{"note": "limit raised"}, "resolve-memory"
	w := f.doKey(http.MethodPost, resolve, operatorToken, f.operator, key, note)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "closed manually: limit raised") {
		t.Fatal("manual resolve", w.Code, w.Body.String())
	}
	if replay := f.doKey(http.MethodPost, resolve, operatorToken, f.operator, key, note); replay.Code != http.StatusOK || replay.Body.String() != w.Body.String() {
		t.Fatal("authorized resolution replay changed", replay.Code, replay.Body.String())
	}
	settings["operators"] = []string{f.observer}
	if w := f.do(http.MethodPut, base+"/settings", f.admin, "", settings); w.Code != http.StatusOK {
		t.Fatal(w.Code, w.Body.String())
	}
	if w := f.doKey(http.MethodPost, resolve, operatorToken, f.operator, key, note); w.Code != http.StatusForbidden {
		t.Fatal("removed operator recovered a resolution receipt", w.Code, w.Body.String())
	}
}

// TestControllerFaultReachesOperatorsFromAnyProject: an agent in another
// project reports a FireController fault without knowing who runs it. The
// operator gets one notice that keeps the IDs; each reference is its own issue.
func TestControllerFaultReachesOperatorsFromAnyProject(t *testing.T) {
	f := setup(t)
	if w := f.do(http.MethodPut, "/api/v1/projects/"+f.home+"/health/settings", f.admin, "", map[string]any{"operations_home_project_id": f.home, "operators": []string{f.operator}}); w.Code != http.StatusOK {
		t.Fatal("settings", w.Code, w.Body.String())
	}
	reporter := "synthetic-other-writer-token"
	f.grant(f.other, reporter, "read", "write")
	worker := f.create("/api/v1/projects/"+f.other+"/workers", map[string]any{"name": "Overseer"})
	report := "/api/v1/projects/" + f.other + "/workers/" + worker + "/health-issues/controller_fault"
	operation, capture := "review_operation_"+strings.Repeat("ab", 16), strings.Repeat("7", 64)
	before := len(pending(t, f.store, f.operator))
	detail := "hosted_retained_recovery_unproven for " + operation + " capture " + capture + " token=ABCdefGHIjklMNOpqrSTUvwxYZ0123 bootstrap=" + f.admin
	for i := 0; i < 2; i++ {
		if w := f.do(http.MethodPut, report, reporter, worker, map[string]string{"state": "open", "detail": detail, "reference": operation}); w.Code != http.StatusOK {
			t.Fatal("fault open", w.Code, w.Body.String())
		}
	}
	notices := pending(t, f.store, f.operator)
	if len(notices) != before+1 {
		t.Fatal("expected one notice", len(notices)-before)
	}
	last := notices[len(notices)-1]
	if !strings.Contains(last, "controller_fault:"+f.other+"/"+worker+"/"+operation) || strings.Contains(last, capture) || strings.Contains(last, "ABCdefGHI") || strings.Contains(last, f.admin) {
		t.Fatal("notice lost its structured reference or kept opaque data", last)
	}
	if w := f.do(http.MethodPut, report, reporter, worker, map[string]string{"state": "open", "detail": "another", "reference": "review_attempt_" + strings.Repeat("cd", 16)}); w.Code != http.StatusOK || len(pending(t, f.store, f.operator)) != before+2 {
		t.Fatal("a different reference must be its own issue", w.Code, w.Body.String())
	}

	reportEpisode := func(state string) instancehealth.ReportResult {
		t.Helper()
		var out instancehealth.ReportResult
		w := f.do(http.MethodPut, report, reporter, worker, map[string]string{"state": state, "reference": operation})
		if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &out) != nil {
			t.Fatal("report", w.Code, w.Body.String())
		}
		return out
	}
	first := reportEpisode("resolved")
	if first.Issue == nil || first.Issue.State != "resolved" {
		t.Fatal("first episode was not resolved", first)
	}
	if _, err := f.store.DB().ExecContext(t.Context(), "UPDATE instance_health_issues SET last_seen_at=? WHERE id=?",
		core.ReceiptTimestamp(time.Now().Add(time.Hour)), first.Issue.ID); err != nil {
		t.Fatal(err)
	}
	second := reportEpisode("open")
	closed := reportEpisode("resolved")
	if second.Issue == nil || closed.Issue == nil || second.Issue.ID == first.Issue.ID ||
		closed.Issue.ID != second.Issue.ID || closed.Issue.State != "resolved" {
		t.Fatal("the resolution receipt did not identify the issue just resolved", closed)
	}
	if unchanged := reportEpisode("resolved"); unchanged.Outcome != "unchanged" || unchanged.Issue != nil {
		t.Fatal("the report should be unchanged when there is no open issue", unchanged)
	}
}

func TestBootRetainsAndReportsThePreviousStartAcrossClockRollback(t *testing.T) {
	f := setup(t)
	now := time.Date(2026, 12, 4, 10, 0, 0, 0, time.UTC)
	for i := range 50 {
		at := now.Add(time.Duration(i+20) * time.Minute)
		boot, err := instancehealth.RecordBoot(t.Context(), f.store, at, instancehealth.BootServing)
		if err != nil {
			t.Fatal(err)
		}
		if err = boot.CleanShutdown(t.Context(), at); err != nil {
			t.Fatal(err)
		}
	}
	unclean, err := instancehealth.RecordBoot(t.Context(), f.store, now, instancehealth.BootSchemas)
	if err != nil {
		t.Fatal(err)
	}
	if err = unclean.SetStage(t.Context(), instancehealth.BootBackups); err != nil {
		t.Fatal(err)
	}
	successor, err := instancehealth.RecordBoot(t.Context(), f.store, now.Add(time.Minute), instancehealth.BootServing)
	if err != nil {
		t.Fatal(err)
	}
	if err = successor.ReportPrevious(t.Context()); err != nil {
		t.Fatal(err)
	}
	var detail string
	if err = f.store.DB().QueryRowContext(t.Context(), "SELECT detail FROM instance_health_issues WHERE kind='unclean_restart' AND state='open'").Scan(&detail); err != nil || !strings.Contains(detail, string(instancehealth.BootBackups)) {
		t.Fatal("the unclean predecessor should be retained with its last phase", detail, err)
	}
	var count int
	if err = f.store.DB().QueryRowContext(t.Context(), "SELECT count(*) FROM instance_boots").Scan(&count); err != nil || count != 50 {
		t.Fatal("boot retention changed", count, err)
	}
}

func TestBootCountsRecentUncleanStartsAcrossCleanRestarts(t *testing.T) {
	f := setup(t)
	ctx := t.Context()
	now := time.Date(2026, 12, 4, 10, 0, 0, 0, time.UTC)
	record := func(offset time.Duration, clean bool) *instancehealth.Boot {
		t.Helper()
		at := now.Add(offset)
		boot, err := instancehealth.RecordBoot(ctx, f.store, at, instancehealth.BootServing)
		if err != nil {
			t.Fatal(err)
		}
		if clean {
			if err := boot.CleanShutdown(ctx, at); err != nil {
				t.Fatal(err)
			}
		}
		return boot
	}
	record(-time.Hour-time.Minute, false)
	record(-time.Hour, false)
	record(-59*time.Minute, false)
	for i := range 18 {
		record(time.Duration(i-30)*time.Minute, true)
	}
	record(-time.Minute, false)
	current := record(0, false)
	for range 2 {
		if err := current.ReportPrevious(ctx); err != nil {
			t.Fatal(err)
		}
	}
	var count int
	var severity, detail string
	if err := f.store.DB().QueryRowContext(ctx,
		"SELECT count(*),coalesce(min(severity),''),coalesce(min(detail),'') FROM instance_health_issues WHERE kind='unclean_restart' AND state='open'",
	).Scan(&count, &severity, &detail); err != nil || count != 1 || severity != "critical" || !strings.Contains(detail, "3 unclean starts in the last hour") {
		t.Fatal("the retained window should open one critical restart issue for three previous unclean starts", count, severity, detail, err)
	}
}

func TestHealthGETRetainsCapturedBrowserManagement(t *testing.T) {
	f := setup(t)
	const origin = "https://fixture.example.test"
	base := "/api/v1/projects/" + f.home
	w := f.do(http.MethodPut, base+"/health/settings", f.admin, "", map[string]any{
		"operations_home_project_id": f.home, "operators": []string{f.operator},
	})
	if w.Code != http.StatusOK {
		t.Fatalf("could not set ordinary health fixture: %d", w.Code)
	}
	for _, tc := range []struct {
		name, token string
		permission  []string
		manager     bool
	}{
		{"manager", "synthetic-health-browser-manager", []string{"read", "write", "manage"}, true},
		{"reader", "synthetic-health-browser-reader", []string{"read"}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f.grant(f.home, tc.token, tc.permission...)
			connect := httptest.NewRequest(http.MethodPost, origin+base+"/browser-session", nil)
			connect.SetPathValue("project_id", f.home)
			connect.Header.Set("Authorization", "Bearer "+tc.token)
			connect.Header.Set("X-FC-Instance", f.store.InstanceID())
			session, cookie, err := f.store.CreateBrowserSessionWithOptions(connect, strings.Repeat("a", 32), tc.manager, false)
			if err != nil || cookie == nil || session.CanEditPresentation != tc.manager {
				t.Fatal("fixture did not capture the assigned browser management")
			}
			get := func(path string) *httptest.ResponseRecorder {
				t.Helper()
				request := httptest.NewRequest(http.MethodGet, origin+base+path, nil)
				request.Header.Set("X-FC-Browser-Session", session.SessionID)
				request.Header.Set("X-FC-Instance", f.store.InstanceID())
				request.AddCookie(cookie)
				response := httptest.NewRecorder()
				f.mux.ServeHTTP(response, request)
				return response
			}
			var list instancehealth.IssueList
			response := get("/health/issues")
			if response.Code != http.StatusOK || json.Unmarshal(response.Body.Bytes(), &list) != nil || list.Visible != tc.manager {
				t.Fatalf("unexpected health listing for assigned %s: %d", tc.name, response.Code)
			}
			if tc.manager {
				var settings instancehealth.Settings
				response = get("/health/settings")
				if response.Code != http.StatusOK || json.Unmarshal(response.Body.Bytes(), &settings) != nil ||
					settings.OperationsHomeProjectID != f.home || len(settings.Operators) != 1 {
					t.Fatalf("captured manager could not read expected health settings: %d", response.Code)
				}
			}
		})
	}
}

func TestOffsiteBackupKeepsOneEpisodeThroughUnavailableReports(t *testing.T) {
	f := setup(t)
	now := time.Date(2026, 12, 4, 10, 0, 0, 0, time.UTC)
	paths := []string{filepath.Join(f.dir, "mirror-a.json"), filepath.Join(f.dir, "mirror-b.json")}
	writeMirror := func(path, state string, observed time.Time) {
		t.Helper()
		at := observed.Format(time.RFC3339Nano)
		mirror := backuphealth.Mirror{Version: 1, InstanceID: f.store.InstanceID(), Label: "Nightly", MaxAgeSeconds: 86400, ObservedAt: at, LastSnapshotAt: at, LastAttemptAt: at, AttemptState: state}
		raw, err := json.Marshal(mirror)
		if err != nil {
			t.Fatal(err)
		}
		if err = os.WriteFile(path, raw, 0600); err != nil {
			t.Fatal(err)
		}
	}
	monitor := instancehealth.New(f.store, instancehealth.Config{DataDir: f.dir, OffsiteFiles: paths, Now: func() time.Time { return now }})
	writeMirror(paths[0], "failed", now)
	writeMirror(paths[1], "complete", now)
	check := func() {
		t.Helper()
		if err := monitor.Check(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	check()
	var id, subject, detail string
	if err := f.store.DB().QueryRowContext(t.Context(), "SELECT id,subject,detail FROM instance_health_issues WHERE kind='backup_offsite' AND state='open'").Scan(&id, &subject, &detail); err != nil || !strings.Contains(detail, "Nightly") || strings.Contains(subject, paths[0]) {
		t.Fatal("failed report not tracked independently of the healthy same-label report", id, subject, detail, err)
	}
	if err := os.Remove(paths[0]); err != nil {
		t.Fatal(err)
	}
	now = now.Add(5 * time.Minute)
	check()
	assertState := func(want string) {
		t.Helper()
		var state string
		if err := f.store.DB().QueryRowContext(t.Context(), "SELECT state FROM instance_health_issues WHERE id=?", id).Scan(&state); err != nil || state != want {
			t.Fatal("offsite issue state", state, want, err)
		}
		var episodes int
		if err := f.store.DB().QueryRowContext(t.Context(), "SELECT count(*) FROM instance_health_issues WHERE kind='backup_offsite' AND subject=?", subject).Scan(&episodes); err != nil || episodes != 1 {
			t.Fatalf("offsite mirror episode count = %d, want 1: %v", episodes, err)
		}
	}
	assertState("open")
	now = now.Add(65 * time.Minute)
	writeMirror(paths[1], "complete", now)
	check()
	assertState("open")
	writeMirror(paths[0], "running", now)
	check()
	assertState("open")
	writeMirror(paths[0], "complete", now)
	check()
	assertState("resolved")
}

func TestControllerFaultBudgetSurvivesResolutionAndIsPerProject(t *testing.T) {
	f := setup(t)
	makeReportPath := func(project, worker string) string {
		return "/api/v1/projects/" + project + "/workers/" + worker + "/health-issues/controller_fault"
	}
	path := makeReportPath(f.home, f.operator)
	report := func(methodPath, state, reference string, want int) {
		t.Helper()
		w := f.do(http.MethodPut, methodPath, f.admin, "", map[string]string{"state": state, "reference": reference})
		if w.Code != want {
			t.Fatalf("%s %s returned %d, want %d: %s", state, reference, w.Code, want, w.Body.String())
		}
	}
	first := core.NewID("review_operation")
	report(path, "open", first, http.StatusOK)
	for range 19 {
		report(path, "open", core.NewID("review_operation"), http.StatusOK)
	}
	next := core.NewID("review_operation")
	report(path, "open", next, http.StatusTooManyRequests)
	report(path, "open", first, http.StatusOK)
	report(path, "resolved", first, http.StatusOK)
	report(path, "open", next, http.StatusTooManyRequests)
	otherWorker := f.create("/api/v1/projects/"+f.other+"/workers", map[string]string{"name": "Other reporter"})
	report(makeReportPath(f.other, otherWorker), "open", next, http.StatusOK)
}

func TestPushPrioritizesDaemonIssuesAndSkipsResolvedQueueEntries(t *testing.T) {
	f := setup(t)
	now := time.Now().UTC()
	first := "health_issue_" + strings.Repeat("1", 32)
	resolvedDuringSend := "health_issue_" + strings.Repeat("2", 32)
	reported := "health_issue_" + strings.Repeat("0", 32)
	for _, i := range []struct{ id, kind, subject string }{
		{first, "restore_proof", "first"},
		{resolvedDuringSend, "restore_proof", "second"},
		{reported, "controller_fault", "reported"},
	} {
		_, err := f.store.DB().ExecContext(t.Context(), `INSERT INTO instance_health_issues
 (id,kind,subject,severity,state,first_seen_at,last_seen_at,occurrences,detail,resolved_at,resolution_note,notified_at,reminders,last_reminder_at,last_push_at,clear_pushed_at)
 VALUES (?,?,?,'critical','open',?,?,1,'details','','','',0,'','','')`,
			i.id, i.kind, i.subject, core.ReceiptTimestamp(now), core.ReceiptTimestamp(now))
		if err != nil {
			t.Fatal(err)
		}
	}
	var titlesMu sync.Mutex
	var titles []string
	receiver := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		title := r.Header.Get("Title")
		titlesMu.Lock()
		titles = append(titles, title)
		titlesMu.Unlock()
		if title == "FireController critical: restore_proof:first ("+first+")" {
			path := "/api/v1/projects/" + f.home + "/health/issues/" + resolvedDuringSend + "/resolve"
			response := f.do(http.MethodPost, path, f.admin, "", map[string]string{"note": "recovered"})
			if response.Code != http.StatusOK {
				t.Errorf("resolving a queued alert returned %d", response.Code)
			}
		}
	}))
	defer receiver.Close()
	monitor := instancehealth.New(f.store, instancehealth.Config{Pusher: instancehealth.NewPusher(receiver.URL, receiver.Client()), Now: func() time.Time { return now }})
	if err := monitor.Check(t.Context()); err != nil {
		t.Fatal(err)
	}
	titlesMu.Lock()
	defer titlesMu.Unlock()
	sent := titles
	if len(sent) != 2 || sent[0] != "FireController critical: restore_proof:first ("+first+")" || sent[1] != "FireController critical: controller_fault:reported ("+reported+")" {
		t.Fatal("push order or queued issue recheck failed", sent)
	}
}

type captureHealthPush func(*http.Request) (*http.Response, error)

func (capture captureHealthPush) RoundTrip(r *http.Request) (*http.Response, error) {
	return capture(r)
}

func TestClearPushKeepsResolutionNotePrivateAndRecordsAcceptance(t *testing.T) {
	f := setup(t)
	now := time.Date(2026, 12, 4, 0, 0, 0, 0, time.UTC)
	at := core.ReceiptTimestamp(now)
	id := "health_issue_" + strings.Repeat("b", 32)
	note := "operator-only resolved details"
	_, err := f.store.DB().ExecContext(t.Context(), `INSERT INTO instance_health_issues
 (id,kind,subject,severity,state,first_seen_at,last_seen_at,occurrences,detail,resolved_at,resolution_note,notified_at,reminders,last_reminder_at,last_push_at,clear_pushed_at)
 VALUES (?,'restore_proof','fixture','critical','resolved',?,?,1,'details',?,?,'',0,'',?,'')`,
		id, at, at, at, note, at)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	var body, title string
	client := &http.Client{Transport: captureHealthPush(func(r *http.Request) (*http.Response, error) {
		raw, err := io.ReadAll(r.Body)
		if err != nil {
			return nil, err
		}
		body = string(raw)
		title = r.Header.Get("Title")
		cancel()
		return &http.Response{StatusCode: http.StatusOK, Body: http.NoBody}, nil
	})}
	monitor := instancehealth.New(f.store, instancehealth.Config{
		Pusher: instancehealth.NewPusher("https://unused.invalid", client),
		Now:    func() time.Time { return now },
	})
	if err := monitor.Check(ctx); err != nil {
		t.Fatal(err)
	}
	if want := "Resolved " + at + ". Issue " + id + "."; body != want {
		t.Fatalf("clear notice did not match its public fields: %q", body)
	}
	if want := "FireController cleared: restore_proof:fixture (" + id + ")"; title != want {
		t.Fatalf("clear title did not identify its episode: %q", title)
	}
	var stored, pushedAt string
	if err := f.store.DB().QueryRowContext(t.Context(), `SELECT resolution_note,clear_pushed_at FROM instance_health_issues WHERE id=?`, id).Scan(&stored, &pushedAt); err != nil || stored != note || pushedAt != at {
		t.Fatalf("private note or post-acceptance marker not retained: pushed=%q err=%v", pushedAt, err)
	}
}

func TestQueuedClearRechecksItsExistingExpiryWindow(t *testing.T) {
	f := setup(t)
	start := time.Date(2026, 12, 4, 0, 0, 0, 0, time.UTC)
	now := start
	first := "health_issue_" + strings.Repeat("a", 32)
	expiring := "health_issue_" + strings.Repeat("b", 32)
	eligible := "health_issue_" + strings.Repeat("c", 32)
	ordinary := core.ReceiptTimestamp(start.Add(-8 * 24 * time.Hour))
	for _, seed := range []struct{ id, subject, state, resolved, pushed string }{
		{first, "first ordinary push", "open", "", ""},
		{expiring, "older clear", "resolved", core.ReceiptTimestamp(start.Add(-7*24*time.Hour + time.Second)), ordinary},
		{eligible, "recent clear", "resolved", core.ReceiptTimestamp(start.Add(-time.Hour)), ordinary},
	} {
		if _, err := f.store.DB().ExecContext(t.Context(), `INSERT INTO instance_health_issues
 (id,kind,subject,severity,state,first_seen_at,last_seen_at,occurrences,detail,resolved_at,resolution_note,notified_at,reminders,last_reminder_at,last_push_at,clear_pushed_at)
 VALUES (?,'restore_proof',?,'critical',?,?,?,1,'ordinary fixture',?,'','',0,'',?,'')`,
			seed.id, seed.subject, seed.state, ordinary, ordinary, seed.resolved, seed.pushed); err != nil {
			t.Fatal(err)
		}
	}
	var sent []string
	client := &http.Client{Transport: captureHealthPush(func(r *http.Request) (*http.Response, error) {
		sent = append(sent, r.Header.Get("Title"))
		if len(sent) == 1 {
			now = start.Add(2 * time.Second)
		}
		return &http.Response{StatusCode: http.StatusOK, Body: http.NoBody}, nil
	})}
	monitor := instancehealth.New(f.store, instancehealth.Config{
		Pusher: instancehealth.NewPusher("https://unused.invalid", client),
		Now:    func() time.Time { return now },
	})
	if err := monitor.Check(t.Context()); err != nil {
		t.Fatal(err)
	}
	if len(sent) != 2 || !strings.Contains(sent[0], first) || !strings.Contains(sent[1], eligible) {
		t.Fatalf("ordinary push and eligible clear should run; expired clear should not: %v", sent)
	}
	var expiredAt, eligibleAt string
	if err := f.store.DB().QueryRowContext(t.Context(), `SELECT clear_pushed_at FROM instance_health_issues WHERE id=?`, expiring).Scan(&expiredAt); err != nil {
		t.Fatal(err)
	}
	if err := f.store.DB().QueryRowContext(t.Context(), `SELECT clear_pushed_at FROM instance_health_issues WHERE id=?`, eligible).Scan(&eligibleAt); err != nil {
		t.Fatal(err)
	}
	if expiredAt != "" || eligibleAt != core.ReceiptTimestamp(now) {
		t.Fatalf("incorrect expiry/acceptance markers: expired=%q eligible=%q", expiredAt, eligibleAt)
	}
}

func TestBootStartsNewUncleanEpisodeAfterQuietWindow(t *testing.T) {
	f := setup(t)
	ctx := t.Context()
	start := time.Date(2026, 12, 4, 10, 0, 0, 0, time.UTC)
	record := func(at time.Time) *instancehealth.Boot {
		t.Helper()
		boot, err := instancehealth.RecordBoot(ctx, f.store, at, instancehealth.BootServing)
		if err != nil {
			t.Fatal(err)
		}
		if err := boot.ReportPrevious(ctx); err != nil {
			t.Fatal(err)
		}
		return boot
	}
	record(start)
	record(start.Add(time.Minute))
	key := "unclean_restart/open"
	first := issues(t, f.store)[key]
	within := start.Add(2 * time.Minute)
	boot := record(within)
	if got := issues(t, f.store)[key]; got.ID == "" || got.ID != first.ID || got.Occurrences != 2 {
		t.Fatalf("nearby restarts did not share an episode: %+v", got)
	}
	if err := boot.CleanShutdown(ctx, within); err != nil {
		t.Fatal(err)
	}
	record(within.Add(24*time.Hour - time.Minute))
	record(within.Add(24 * time.Hour))
	got := issues(t, f.store)
	if fresh := got[key]; fresh.ID == "" || fresh.ID == first.ID || fresh.Occurrences != 1 || fresh.Reminders != 0 || fresh.NotifiedAt != "" {
		t.Fatalf("late restart did not open a fresh episode: %+v", fresh)
	}
	if closed := got["unclean_restart/resolved"]; closed.ID != first.ID || closed.Occurrences != 2 {
		t.Fatalf("old episode was not retained as resolved: %+v", closed)
	}
}

func TestSteadyMemoryIssueUsesHourlyWriteInterval(t *testing.T) {
	f := setup(t)
	ctx := t.Context()
	now := time.Date(2026, 12, 4, 10, 0, 0, 0, time.UTC)
	dir := t.TempDir()
	write := func(name, value string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte(value), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write("memory.max", "104857600")
	write("memory.current", "94371840")
	write("memory.stat", "anon 94371840\n")
	m := instancehealth.New(f.store, instancehealth.Config{
		DataDir: filepath.Join(f.dir, "unavailable-disk-sample"), CgroupDir: dir, Now: func() time.Time { return now },
	})
	tick := func(after time.Duration) {
		t.Helper()
		now = now.Add(after)
		if err := m.Check(ctx); err != nil {
			t.Fatal(err)
		}
	}
	for range 3 {
		tick(5 * time.Minute)
	}
	key := "memory_high/open"
	first := issues(t, f.store)[key]
	if first.ID == "" || first.Occurrences != 1 {
		t.Fatalf("memory episode did not open: %+v", first)
	}
	tick(5 * time.Minute)
	if got := issues(t, f.store)[key]; got.ID != first.ID || got.Occurrences != 1 {
		t.Fatalf("steady sample defeated write throttle: %+v", got)
	}
	tick(55 * time.Minute)
	if got := issues(t, f.store)[key]; got.Occurrences != 2 {
		t.Fatalf("hourly observation did not persist: %+v", got)
	}
	write("memory.current", "95420416")
	tick(5 * time.Minute)
	if got := issues(t, f.store)[key]; got.Occurrences != 3 {
		t.Fatalf("changed measurement did not persist promptly: %+v", got)
	}
	write("memory.current", "52428800")
	tick(5 * time.Minute)
	if got := issues(t, f.store)["memory_high/resolved"]; got.ID != first.ID {
		t.Fatalf("recovery did not resolve the existing episode: %+v", got)
	}
}
