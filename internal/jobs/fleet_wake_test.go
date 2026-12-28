package jobs_test

import (
	"context"
	"database/sql"
	"fmt"
	"net/http"
	"net/url"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/client"
	"github.com/FireController-FireDevOps/FireController/internal/core"
	"github.com/FireController-FireDevOps/FireController/internal/inbox"
	"github.com/FireController-FireDevOps/FireController/internal/jobs"
)

func TestFleetWakeReportRetainedCausesAndIsolation(t *testing.T) {
	a, p, token, worker, source, job, _ := primaryFixture(t)
	if err := inbox.EnsureSchema(t.Context(), a.store); err != nil {
		t.Fatal(err)
	}
	inbox.Register(a.mux, a.store)
	base := "/api/v1/projects/" + p
	progressOK(t, a.callWorker("PUT", base+"/workers/"+worker+"/wake-location", grantWakeConnector(t, a, p, worker, "report-worker-bound-wake"), worker, "report-claim", map[string]any{"kind": "codex", "host": "test-host", "target": "01a1fb81-dc7a-7f33-bdee-000000000001"}), 200)
	for i := 0; i < 3; i++ {
		progressOK(t, a.callWorker("POST", base+"/messages", token, source, fmt.Sprintf("report-msg-%d", i), map[string]any{"recipient_worker_id": worker, "body": "PRIVATE MESSAGE BODY"}), 201)
	}
	progressOK(t, a.callWorker("PATCH", base+"/jobs/"+job, token, source, "report-park", map[string]any{"expected_revision": 1, "status": "parked"}), 200)
	// A configured destination with no attention still appears after noisy rows.
	progressOK(t, a.callWorker("PUT", base+"/workers/"+source+"/wake-location", grantWakeConnector(t, a, p, source, "report-source-bound-wake"), source, "report-quiet-claim", map[string]any{"kind": "codex", "host": "test-host", "target": "quiet-chat"}), 200)
	otherProject := a.createProject("report-other", "synthetic/report-other")
	otherWorker := a.createWorker(otherProject, "PRIVATE OTHER PROJECT")
	otherToken := a.grant(otherProject, "report-other-token", "read", "write")
	progressOK(t, a.callWorker("PUT", "/api/v1/projects/"+otherProject+"/workers/"+otherWorker+"/wake-location", grantWakeConnector(t, a, otherProject, otherWorker, "report-other-bound-wake"), otherWorker, "report-other-claim", map[string]any{"kind": "codex", "host": "private-host", "target": "01a1fb81-dc7a-7f33-bdee-00000000000b"}), 200)
	reader := a.grant(p, "report-reader", "read")
	manager := a.grant(p, "report-manager", "manage")
	// Same credential can read the other project, but manages only this one.
	if _, err := a.store.DB().Exec(`INSERT INTO grants(credential_id,project_id,can_read,can_write,can_manage) SELECT credential_id,?,1,0,0 FROM grants WHERE project_id=? AND can_manage=1`, otherProject, p); err != nil {
		t.Fatal(err)
	}
	read := func(query string) client.FleetWakeReport {
		t.Helper()
		r := a.call("GET", base+"/wake/report"+query, manager, "", nil)
		progressOK(t, r, 200)
		if strings.Contains(r.Body.String(), "PRIVATE") || strings.Contains(r.Body.String(), "01a1fb81-dc7a-7f33-bdee-00000000000b") || strings.Contains(r.Body.String(), otherWorker) {
			t.Fatalf("private source exposed: %s", r.Body)
		}
		var value client.FleetWakeReport
		decodeResponse(t, r, &value)
		return value
	}
	before := progressState(t, a)
	value := read("")
	if value.ProjectID != p || value.ScanLimited == nil || *value.ScanLimited || len(value.Coverage) == 0 || len(value.Items) != 4 || value.Omitted != 0 {
		t.Fatalf("report: %+v", value)
	}
	noisy := value.Items[0]
	if noisy.Cause != "message.sent" || noisy.Count != 3 || noisy.SourceWorkerID != source || noisy.WorkerID != worker || !noisy.Configured || noisy.Target != "01a1fb81-dc7a-7f33-bdee-000000000001" || noisy.AttemptedCount != nil || noisy.DeliveredCount != nil || noisy.NextFireAt != nil {
		t.Fatalf("noisy row: %+v", noisy)
	}
	var parked, configured bool
	for _, row := range value.Items {
		if row.RelatedID == job {
			parked = reflect.DeepEqual(row.Flags, []string{"job_parked_now"})
		}
		if row.WorkerID == source {
			configured = row.Cause == "wake_location" && row.Count == 0 && row.Kind == "codex"
		}
	}
	if !parked || !configured {
		t.Fatalf("missing current state: %+v", value.Items)
	}
	if one := read("?limit=1"); len(one.Items) != 1 || one.Omitted != 3 {
		t.Fatal(one)
	}
	if quiet := read("?worker_id=" + url.QueryEscape(source)); len(quiet.Items) != 1 || quiet.Items[0].WorkerID != source {
		t.Fatal(quiet)
	}
	projectReadResponse := a.call("GET", base+"/wake/report", reader, "", nil)
	progressOK(t, projectReadResponse, 200)
	var projected client.FleetWakeReport
	decodeResponse(t, projectReadResponse, &projected)
	if projected.ProjectID != p || projected.Projection != "project_read" || projected.EventsScanned != 2 || projected.ScanLimited != nil || len(projected.Items) != 3 {
		t.Fatalf("unexpected project-read projection: %+v", projected)
	}
	if value.Projection != "" {
		t.Fatal("manager wire shape changed")
	}
	for _, row := range projected.Items {
		if row.Cause == "message.sent" || row.SourceWorkerID != "" || row.SampleResourceID != "" || row.Kind != "" || row.Host != "" || row.Target != "" {
			t.Fatalf("project read exposed private fleet metadata: %+v", row)
		}
	}
	var readParked, readConfigured bool
	for _, row := range projected.Items {
		if row.RelatedID == job {
			readParked = row.RelatedKind == "job" && row.Configured &&
				reflect.DeepEqual(row.Flags, []string{"job_parked_now"})
		}
		if row.Cause == "wake_location" && row.WorkerID == source {
			readConfigured = row.Configured
		}
	}
	if !readParked || !readConfigured {
		t.Fatalf("safe blocker or worker state dropped: %+v", projected.Items)
	}
	if !reflect.DeepEqual(before, progressState(t, a)) {
		t.Fatal("read changed durable job/event/receipt state")
	}
	for _, query := range []string{"?hours=0", "?hours=169", "?limit=0", "?limit=101", "?limit=1&limit=2", "?worker_id=", "?unknown=1"} {
		progressOK(t, a.call("GET", base+"/wake/report"+query, manager, "", nil), 400)
	}
	progressOK(t, a.call("GET", base+"/wake/report?worker_id="+otherWorker, reader, "", nil), 404)
	progressOK(t, a.call("GET", "/api/v1/projects/"+otherProject+"/wake/report", manager, "", nil), 200)
	progressOK(t, a.call("GET", "/api/v1/projects/"+otherProject+"/wake/report", reader, "", nil), 403)
	for _, query := range []string{"", "?worker_id=" + source, "?worker_id=" + worker} {
		r := a.call("GET", base+"/wake/report"+query, otherToken, "", nil)
		progressOK(t, r, 403)
		if strings.Contains(r.Body.String(), "items") || strings.Contains(r.Body.String(), worker) || strings.Contains(r.Body.String(), source) {
			t.Fatal("report details exposed in refusal", r.Body)
		}
	}
	progressOK(t, a.call("GET", base+"/wake/report", "", "", nil), 401)
}

func TestFleetWakeReportDuplicateTuplesPreserveMetadataAndSample(t *testing.T) {
	a, p, _, worker, source, _, _ := primaryFixture(t)
	if err := inbox.EnsureSchema(t.Context(), a.store); err != nil {
		t.Fatal(err)
	}
	manager := a.grant(p, "report-duplicate-manager", "manage")
	reader := a.grant(p, "report-duplicate-reader", "read")
	newerTime := time.Now().UTC().Add(-time.Minute).Format(time.RFC3339Nano)
	olderTime := time.Now().UTC().Add(-2 * time.Minute).Format(time.RFC3339Nano)
	insert := func(id, at, sender string) {
		t.Helper()
		if _, err := a.store.DB().Exec(`INSERT INTO events(project_id,event_type,resource_id,revision,actor_id,payload_json,created_at)
 VALUES(?,'message.sent',?,1,'synthetic',json_object('recipient_worker_id',?,'sender_worker_id',?),?)`, p, id, worker, sender, at); err != nil {
			t.Fatal(err)
		}
	}
	for i := 0; i < 2; i++ {
		insert("message_old", newerTime, source)
	}
	// Newest sequence supplies the sample even when its timestamp is older.
	for i := 0; i < 2; i++ {
		insert("message_new", olderTime, source)
	}
	insert("message_other", newerTime, worker)
	// Raw payloads that differ in whitespace must still contribute to the
	// same decoded report group, without changing any identity or time.
	if _, err := a.store.DB().Exec(`UPDATE events SET payload_json=' '||payload_json WHERE sequence=(SELECT min(sequence) FROM events WHERE project_id=? AND resource_id='message_old')`, p); err != nil {
		t.Fatal(err)
	}
	base := "/api/v1/projects/" + p + "/wake/report?worker_id=" + url.QueryEscape(worker)
	r := a.call("GET", base, manager, "", nil)
	progressOK(t, r, 200)
	var value client.FleetWakeReport
	decodeResponse(t, r, &value)
	var found, other bool
	for _, item := range value.Items {
		if item.Cause != "message.sent" {
			continue
		}
		switch item.SourceWorkerID {
		case source:
			if item.Count != 4 || item.SampleResourceID != "message_new" || item.FirstAt != olderTime || item.LastAt != newerTime || item.Source != "retained_unknown" {
				t.Fatal("duplicate tuples changed exact count/time/sample", item)
			}
			found = true
		case worker:
			if item.Count != 1 || item.SampleResourceID != "message_other" {
				t.Fatal("distinct sender merged", item)
			}
			other = true
		}
	}
	if !found || !other {
		t.Fatal("missing distinct groups", value)
	}
	// Even duplicated malformed visible time must refuse the manager's read,
	// but the private message suffix must be filtered before parsing for readers.
	insert("message_bad", "not-a-time", source)
	insert("message_bad", "not-a-time", source)
	progressOK(t, a.call("GET", base, manager, "", nil), 500)
	r = a.call("GET", base, reader, "", nil)
	progressOK(t, r, 200)
	decodeResponse(t, r, &value)
	for _, item := range value.Items {
		if item.Cause == "message.sent" {
			t.Fatal("private attention reached reader", item)
		}
	}
	// Distinct malformed raw payloads are never mistaken for a valid tuple;
	// even repeated invalid JSON must fail closed for a manager. Readers
	// must neither parse nor disclose the private events.
	if _, err := a.store.DB().Exec(`DELETE FROM events WHERE project_id=? AND resource_id='message_bad'`, p); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		if _, err := a.store.DB().Exec(`INSERT INTO events(project_id,event_type,resource_id,revision,actor_id,payload_json,created_at)
 VALUES(?,'message.sent','message_json_bad',1,'synthetic','{',?)`, p, newerTime); err != nil {
			t.Fatal(err)
		}
	}
	progressOK(t, a.call("GET", base, manager, "", nil), 500)
	progressOK(t, a.call("GET", base, reader, "", nil), 200)
}

func TestFleetWakeReportBoundedSuffixAndTimeWindow(t *testing.T) {
	a, p, _, worker, _, _, _ := primaryFixture(t)
	token := a.grant(p, "report-window-manager", "manage")
	if err := inbox.EnsureSchema(t.Context(), a.store); err != nil {
		t.Fatal(err)
	}
	// Use synthetic durable events to cover retention and bounded-scan behavior
	// without constructing thousands of jobs or messages.
	old := time.Now().UTC().Add(-48 * time.Hour).Format(time.RFC3339Nano)
	if _, err := a.store.DB().Exec(`UPDATE events SET created_at=? WHERE project_id=?`, old, p); err != nil {
		t.Fatal(err)
	}
	base := "/api/v1/projects/" + p + "/wake/report"
	read := func(query string) client.FleetWakeReport {
		r := a.call("GET", base+query, token, "", nil)
		progressOK(t, r, 200)
		var value client.FleetWakeReport
		decodeResponse(t, r, &value)
		return value
	}
	if value := read(""); len(value.Items) != 0 {
		t.Fatal(value)
	}
	if value := read("?hours=72"); len(value.Items) != 2 {
		t.Fatal(value)
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	if _, err := a.store.DB().Exec(`WITH RECURSIVE n(x) AS (SELECT 1 UNION ALL SELECT x+1 FROM n WHERE x<10001)
 INSERT INTO events(project_id,event_type,resource_id,revision,actor_id,payload_json,created_at)
 SELECT ?,'report.synthetic','synthetic',1,'synthetic','{}',? FROM n`, p, now); err != nil {
		t.Fatal(err)
	}
	value := read("?worker_id=" + worker + "&hours=72")
	if value.ScanLimited == nil || !*value.ScanLimited || value.EventsScanned != 10000 || len(value.Items) != 0 {
		t.Fatalf("unbounded scan/filter: %+v", value)
	}
}

func TestFleetWakeReportControllerMetadataAndQuietPolicy(t *testing.T) {
	a, p, token, worker, _, _, _ := primaryFixture(t)
	if err := inbox.EnsureSchema(t.Context(), a.store); err != nil {
		t.Fatal(err)
	}
	err := a.store.BackgroundWrite(t.Context(), func(ctx context.Context, tx *sql.Tx) error {
		scope := core.Scope{ProjectID: p, PrincipalID: "service-test"}
		if _, err := inbox.PublishControllerAttention(ctx, tx, scope, "report-terminal", worker, "PRIVATE notice body", inbox.Attention{PullNumber: 42, Kind: inbox.AttentionTerminal}); err != nil {
			return err
		}
		for _, notice := range []struct {
			key, branch string
			quiet       int
		}{{"report-quiet", "develop", 1}, {"report-audible", "feature/report", 0}} {
			id, err := inbox.PublishControllerAttention(ctx, tx, scope, notice.key, worker, "PRIVATE branch body", inbox.Attention{PullNumber: 43 + int64(notice.quiet), Kind: inbox.AttentionTerminal})
			if err != nil {
				return err
			}
			if _, err = tx.ExecContext(ctx, "DELETE FROM inbox_attention WHERE project_id=? AND message_id=?", p, id); err != nil {
				return err
			}
			if _, err = tx.ExecContext(ctx, "INSERT INTO inbox_contact_notices(project_id,message_id,kind,branch,pull_number,checks,quiet,inactive) VALUES(?,?,'branch_red',?,0,'check',?,0)", p, id, notice.branch, notice.quiet); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	progressOK(t, a.callWorker("PUT", "/api/v1/projects/"+p+"/workers/"+worker+"/pause", token, worker, "report-pause", map[string]any{"expected_revision": 0, "paused": true, "reason": "PRIVATE pause prose"}), 200)
	manager := a.grant(p, "report-notice-manager", "manage")
	r := a.call("GET", "/api/v1/projects/"+p+"/wake/report?worker_id="+worker, manager, "", nil)
	progressOK(t, r, 200)
	if strings.Contains(r.Body.String(), "PRIVATE") {
		t.Fatal(r.Body.String())
	}
	var value client.FleetWakeReport
	decodeResponse(t, r, &value)
	var notice bool
	branchRows := 0
	for _, item := range value.Items {
		if !item.Paused {
			t.Fatal("current pause missing", item)
		}
		if item.Source == "controller:branch_red" {
			branchRows++
			if item.RelatedKind != "branch" || item.RelatedID != "feature/report" || item.Count != 1 {
				t.Fatal("quiet branch policy or related metadata changed", item)
			}
			continue
		}
		if item.Cause == "message.sent" {
			if item.Count != 1 || item.Source != "controller:pull_terminal" || item.RelatedKind != "pull" || item.RelatedID != "42" {
				t.Fatal("quiet policy or related metadata changed", item)
			}
			notice = true
		}
	}
	if !notice || branchRows != 1 {
		t.Fatal("controller notice absent", value)
	}
}

func TestFleetWakeReportDistinguishesIdleAttentionFromAnUnacknowledgedInbox(t *testing.T) {
	a, project, token, _, source, _, _ := primaryFixture(t)
	if err := inbox.EnsureSchema(t.Context(), a.store); err != nil {
		t.Fatal(err)
	}
	inbox.Register(a.mux, a.store)
	idle := a.createWorker(project, "Waiting for stack parent")
	manager := a.grant(project, "fleet-idle-manager", "manage")
	base := "/api/v1/projects/" + project
	progressOK(t, a.callWorker("POST", base+"/messages", token, source, "idle-retained-attention",
		map[string]any{"recipient_worker_id": idle, "body": "Status: waiting for stack parent."}), 201)
	read := func() client.FleetWakeReportItem {
		t.Helper()
		r := a.call("GET", base+"/wake/report?worker_id="+url.QueryEscape(idle), manager, "", nil)
		progressOK(t, r, 200)
		var report client.FleetWakeReport
		decodeResponse(t, r, &report)
		if len(report.Items) != 1 {
			t.Fatalf("expected one retained attention observation: %+v", report)
		}
		return report.Items[0]
	}
	pending := read()
	if !reflect.DeepEqual(pending.Flags, []string{"no_active_assigned_jobs_now"}) {
		t.Fatalf("unacknowledged inbox work must not be marked empty: %+v", pending)
	}
	if _, err := a.store.DB().Exec("UPDATE inbox_recipient_state SET seen=1,acknowledged=1 WHERE project_id=? AND worker_id=? AND message_id=?",
		project, idle, pending.SampleResourceID); err != nil {
		t.Fatal(err)
	}
	empty := read()
	if empty.Count != 1 || !reflect.DeepEqual(empty.Flags, []string{"no_active_assigned_jobs_now", "no_pending_inbox_receipts_now"}) ||
		empty.AttemptedCount != nil || empty.DeliveredCount != nil || empty.NextFireAt != nil {
		t.Fatalf("idle attention is not delivery evidence: %+v", empty)
	}
}

// A project-reader can see the bounded job-ready rows, but not whether hidden
// events exhausted the suffix. Null is distinct from a proven untruncated scan.
func TestFleetWakeReportReaderDoesNotDisclosePrivateSuffixOverflow(t *testing.T) {
	a, p, _, worker, _, job, _ := primaryFixture(t)
	reader := a.grant(p, "fleet-overflow-reader", "read")
	manager := a.grant(p, "fleet-overflow-manager", "manage")
	if err := inbox.EnsureSchema(t.Context(), a.store); err != nil {
		t.Fatal(err)
	}
	base := "/api/v1/projects/" + p + "/wake/report?worker_id=" + url.QueryEscape(worker)
	read := func(token string) client.FleetWakeReport {
		t.Helper()
		r := a.call("GET", base, token, "", nil)
		progressOK(t, r, 200)
		var result client.FleetWakeReport
		decodeResponse(t, r, &result)
		if token == reader && !strings.Contains(r.Body.String(), `"scan_limited":null`) {
			t.Fatal("reader scan truncation must be explicitly unknown", r.Body)
		}
		return result
	}
	before := read(reader)
	if before.ScanLimited != nil {
		t.Fatal("reader reported known suffix completeness", before)
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	if _, err := a.store.DB().Exec(`WITH RECURSIVE n(x) AS (SELECT 1 UNION ALL SELECT x+1 FROM n WHERE x<10001)
 INSERT INTO events(project_id,event_type,resource_id,revision,actor_id,payload_json,created_at)
 SELECT ?,'job.ready',?,1,'synthetic',json_object('recipient_worker_id',?),? FROM n`, p, job, worker, now); err != nil {
		t.Fatal(err)
	}
	full := read(reader)
	if full.ScanLimited != nil || full.EventsScanned != 10000 || full.Omitted != 0 || len(full.Items) != 1 || full.Items[0].Count != 10000 {
		t.Fatalf("reader visible suffix is not bounded/unknown: %+v", full)
	}
	admin := read(manager)
	if admin.ScanLimited == nil || !*admin.ScanLimited || admin.EventsScanned != 10000 {
		t.Fatalf("manager lost actual overflow evidence: %+v", admin)
	}
	// Hidden events can fill the entire project suffix. Reader metadata
	// still must not disclose the private event count or its overflow.
	if _, err := a.store.DB().Exec(`WITH RECURSIVE n(x) AS (SELECT 1 UNION ALL SELECT x+1 FROM n WHERE x<10001)
 INSERT INTO events(project_id,event_type,resource_id,revision,actor_id,payload_json,created_at)
 SELECT ?,'message.sent','hidden',1,'synthetic','{}',? FROM n`, p, now); err != nil {
		t.Fatal(err)
	}
	hidden := read(reader)
	if hidden.ScanLimited != nil || hidden.EventsScanned != 0 || hidden.Omitted != 0 || len(hidden.Items) != 0 {
		t.Fatalf("private event suffix disclosed: %+v", hidden)
	}
}

func TestFleetWakeReportRetainedLongWorkerAfterStartup(t *testing.T) {
	a := setupAPI(t)
	project := a.createProject("retained-report", "owner/retained-report")
	token := a.grant(project, "retained-report-writer", "read", "write")
	manager := a.grant(project, "retained-report-manager", "manage")
	reader := a.grant(project, "retained-report-reader", "read")
	recipient, jobOwner, source := strings.Repeat("w", 129), strings.Repeat("j", 300), "retained source"
	for _, id := range []string{recipient, jobOwner, source} {
		if _, err := a.store.DB().ExecContext(t.Context(), "INSERT INTO workers(project_id,id,name) VALUES(?,?,?)", project, id, "Retained "+id[:1]); err != nil {
			t.Fatal(err)
		}
	}
	// Reopen the existing supported database, rather than relying only on a
	// post-startup insertion into the workers table.
	var dbPath string
	if err := a.store.DB().QueryRowContext(t.Context(), "SELECT file FROM pragma_database_list WHERE name='main'").Scan(&dbPath); err != nil {
		t.Fatal(err)
	}
	if err := a.store.Close(); err != nil {
		t.Fatal(err)
	}
	store, err := core.Open(t.Context(), filepath.Dir(dbPath))
	if err != nil {
		t.Fatal("startup rejected retained worker", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	a.store = store
	if err := jobs.EnsureSchema(t.Context(), store); err != nil {
		t.Fatal(err)
	}
	if err := inbox.EnsureSchema(t.Context(), store); err != nil {
		t.Fatal(err)
	}
	a.mux = http.NewServeMux()
	jobs.Register(a.mux, store)
	inbox.Register(a.mux, store)
	base := "/api/v1/projects/" + project
	progressOK(t, a.callWorker("POST", base+"/messages", token, source, "retained-report-message",
		map[string]any{"recipient_worker_id": recipient, "body": "PRIVATE message"}), 201)
	// A retained recipient is valid without expanding the sender-header contract.
	progressOK(t, a.callWorker("POST", base+"/messages", token, recipient, "retained-report-refused-sender",
		map[string]any{"recipient_worker_id": source, "body": "Refused attribution"}), 400)
	progressOK(t, a.call("POST", base+"/jobs", a.admin, "retained-report-job",
		map[string]any{"title": "Retained owner active job", "worker_id": jobOwner, "status": "active"}), 201)
	for _, tc := range []struct {
		token, query string
		want         int
	}{
		{manager, "", 2},
		{manager, "?worker_id=" + url.QueryEscape(recipient), 1},
		{manager, "?worker_id=" + url.QueryEscape(jobOwner), 1},
		{reader, "?worker_id=" + url.QueryEscape(recipient), 0},
		{reader, "?worker_id=" + url.QueryEscape(jobOwner), 1},
	} {
		response := a.call("GET", base+"/wake/report"+tc.query, tc.token, "", nil)
		progressOK(t, response, 200)
		var report client.FleetWakeReport
		decodeResponse(t, response, &report)
		if len(report.Items) != tc.want || strings.Contains(response.Body.String(), "PRIVATE") {
			t.Fatal("retained evidence cardinality or privacy changed", report)
		}
		for _, item := range report.Items {
			switch item.WorkerID {
			case recipient:
				if item.Cause != "message.sent" || item.Count != 1 || item.SourceWorkerID != source || tc.token != manager {
					t.Fatal("retained recipient or source changed", item)
				}
			case jobOwner:
				if item.Cause != "job.ready" || item.Count != 1 || item.RelatedKind != "job" {
					t.Fatal("retained job owner changed", item)
				}
			default:
				t.Fatal("unexpected worker row", item)
			}
		}
	}
	progressOK(t, a.call("GET", base+"/wake/report?worker_id="+strings.Repeat("x", 129), manager, "", nil), 404)
}
