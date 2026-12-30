package jobs_test

import (
	"bufio"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/client"
	"github.com/FireController-FireDevOps/FireController/internal/core"
	"github.com/FireController-FireDevOps/FireController/internal/inbox"
	"github.com/FireController-FireDevOps/FireController/internal/server"
)

func TestHostWakeAttention(t *testing.T) {
	a, p, writer, scout, dispatch, _, _ := primaryFixture(t)
	if err := inbox.EnsureSchema(t.Context(), a.store); err != nil {
		t.Fatal(err)
	}
	inbox.Register(a.mux, a.store)
	manager := "wake-operator"
	base := "/api/v1/projects/" + p
	permissions := []string{"read", "write", "manage"}
	hash := sha256.Sum256([]byte(manager))
	grant := a.call("POST", base+"/credentials", a.admin, "wake-operator-grant", map[string]any{"token_sha256": hex.EncodeToString(hash[:]), "any_worker": true, "permissions": permissions})
	progressOK(t, grant, 200)
	var credential receipt
	decodeResponse(t, grant, &credential)
	location := func(w string) string { return base + "/workers/" + w + "/wake-location" }
	claim := func(token, worker, key, host, target string, enrolled bool, status int) {
		t.Helper()
		progressOK(t, a.callWorker("PUT", location(worker), token, worker, key, map[string]any{"kind": "codex", "host": host, "target": target, "host_wake": enrolled}), status)
	}
	msg := func(key, recipient string) string {
		t.Helper()
		r := a.callWorker("POST", base+"/messages", writer, dispatch, key, map[string]any{"recipient_worker_id": recipient, "body": "private-note-" + key})
		progressOK(t, r, 201)
		var result receipt
		decodeResponse(t, r, &result)
		return result.ID
	}
	feed := func(project, token, host, cursor string, limit, status int) client.HostWakeAttentionPage {
		t.Helper()
		r := a.call("GET", "/api/v1/projects/"+project+"/wake/attention?host="+host+"&cursor="+url.QueryEscape(cursor)+"&limit="+strconv.Itoa(limit), token, "", nil)
		progressOK(t, r, status)
		if status != 200 {
			return client.HostWakeAttentionPage{}
		}
		if strings.Contains(r.Body.String(), "private-note") || strings.Contains(r.Body.String(), "resource_id") || strings.Contains(r.Body.String(), "payload") || strings.Contains(r.Body.String(), "sender") {
			t.Fatalf("feed exposed message details: %s", r.Body)
		}
		var page client.HostWakeAttentionPage
		decodeResponse(t, r, &page)
		if page.NextCursor == "" {
			t.Fatal("no cursor")
		}
		return page
	}
	check := func(host string, generation int64, status int) {
		t.Helper()
		r := a.call("GET", base+"/wake/claims/"+scout+"?host="+host+"&generation="+strconv.FormatInt(generation, 10), manager, "", nil)
		progressOK(t, r, status)
		if status != 200 {
			return
		}
		var result client.HostWakeClaim
		decodeResponse(t, r, &result)
		if result.ClaimGeneration != generation || result.Kind != "codex" || result.WorkerID != scout || result.Target != "01a1fb81-dc7a-7f33-bdee-000000000001" {
			t.Fatalf("claim %+v", result)
		}
	}
	// A worker's own Codex claim is enrolled with no manager step, whatever
	// host_wake says; a repeat by another client keeps that self-claim.
	claim(writer, scout, "scout-self-claim", "BenDesktop", "01a1fb81-dc7a-7f33-bdee-000000000001", false, 200)
	progressOK(t, a.callWorker("PUT", location(scout), manager, dispatch, "repeat-by-other", map[string]any{"kind": "codex", "host": "BenDesktop", "target": "01a1fb81-dc7a-7f33-bdee-000000000001", "host_wake": true}), 200)
	// A location set for another worker is never enrolled.
	progressOK(t, a.callWorker("PUT", location(dispatch), writer, scout, "claimed-for-other", map[string]any{"kind": "codex", "host": "BenDesktop", "target": "01a1fb81-dc7a-7f33-bdee-000000000002"}), 200)
	other := a.createWorker(p, "Other Host")
	claim(manager, other, "foreign-host", "OtherHost", "01a1fb81-dc7a-7f33-bdee-000000000003", true, 200)
	backlog := func(token, host string, status int) client.HostWakeBacklogPage {
		t.Helper()
		r := a.call("GET", base+"/wake/backlog?host="+host, token, "", nil)
		progressOK(t, r, status)
		var page client.HostWakeBacklogPage
		if status == 200 {
			decodeResponse(t, r, &page)
			if strings.Contains(r.Body.String(), "private-note") || strings.Contains(r.Body.String(), "sender") {
				t.Fatalf("backlog discovery exposed content: %s", r.Body)
			}
		}
		return page
	}
	oldScout := msg("preexisting", scout)
	oldDispatch := msg("preexisting-unenrolled", dispatch)
	oldOther := msg("preexisting-other-host", other)
	old := time.Now().Add(-2 * time.Hour).UTC().Format(time.RFC3339Nano)
	if _, err := a.store.DB().Exec(`UPDATE inbox_messages SET created_at=? WHERE id IN (?,?,?)`, old, oldScout, oldDispatch, oldOther); err != nil {
		t.Fatal(err)
	}
	backlog(writer, "BenDesktop", 403)
	firstBacklog := backlog(manager, "BenDesktop", 200)
	if len(firstBacklog.Items) != 1 || firstBacklog.Items[0].WorkerID != scout || firstBacklog.Items[0].OldestAt != old {
		t.Fatalf("unexpected backlog discovery: %+v", firstBacklog)
	}
	first := feed(p, manager, "BENDESKTOP", "", 1, 200)
	if len(first.Items) != 0 || first.HasMore {
		t.Fatalf("initial feed replayed: %+v", first)
	}
	feed(p, writer, "bendESKTOP", first.NextCursor, 1, 403)
	feed(p, manager, "OtherHost", first.NextCursor, 1, 400)
	different := a.createProject("different-scope", "synthetic/different-scope")
	feed(different, a.admin, "BenDesktop", first.NextCursor, 1, 400)
	msg("eligible", scout)
	msg("legacy-excluded", dispatch)
	msg("foreign-excluded", other)
	progressOK(t, a.callWorker("POST", base+"/jobs", writer, dispatch, "ready-job", map[string]any{"worker_id": scout, "title": "Private job"}), 201)
	page1 := feed(p, manager, "bendESKTOP", first.NextCursor, 1, 200)
	if len(page1.Items) != 1 || !page1.HasMore || page1.Items[0].WorkerID != scout || page1.Items[0].EventType != "message.sent" {
		t.Fatalf("first page %+v", page1)
	}
	page2 := feed(p, manager, "BenDesktop", page1.NextCursor, 1, 200)
	if len(page2.Items) != 1 || page2.HasMore || page2.Items[0].WorkerID != scout || page2.Items[0].EventType != "job.ready" || page2.Items[0].JobID != "" || page2.Items[0].Sequence <= page1.Items[0].Sequence {
		t.Fatalf("second page %+v", page2)
	}
	generation := page1.Items[0].ClaimGeneration
	check("BenDesktop", generation, 200)
	check("WrongHost", generation, 404)
	claim(manager, scout, "same-generation", "BenDesktop", "01a1fb81-dc7a-7f33-bdee-000000000001", false, 200)
	check("BenDesktop", generation, 200)
	progressOK(t, a.call("PUT", pausePath(p, scout), writer, "pause-host", pauseRequest(0, true, "Quiet")), 200)
	check("BenDesktop", generation, 404)
	if pausedBacklog := backlog(manager, "BenDesktop", 200); len(pausedBacklog.Items) != 0 {
		t.Fatalf("paused worker exposed in backlog: %+v", pausedBacklog)
	}
	msg("paused", scout)
	paused := feed(p, manager, "BenDesktop", page2.NextCursor, 10, 200)
	if len(paused.Items) != 0 {
		t.Fatalf("paused item %+v", paused)
	}
	progressOK(t, a.call("PUT", pausePath(p, scout), writer, "resume-host", pauseRequest(1, false, "")), 200)
	check("BenDesktop", generation, 200)
	// Resuming makes the worker's active job ready again.
	resumed := feed(p, manager, "BenDesktop", paused.NextCursor, 10, 200)
	if len(resumed.Items) != 1 || resumed.Items[0].WorkerID != scout || resumed.Items[0].EventType != "job.ready" {
		t.Fatalf("resumed page %+v", resumed)
	}
	progressOK(t, a.callWorker("POST", base+"/messages/"+oldScout+"/ack", manager, scout, "ack-old", struct{}{}), 200)
	if cleared := backlog(manager, "BenDesktop", 200); len(cleared.Items) != 0 {
		t.Fatalf("acknowledged message still in backlog: %+v", cleared)
	}
	if err := a.store.BackgroundWrite(t.Context(), func(ctx context.Context, tx *sql.Tx) error {
		if err := inbox.PublishBranchNotice(ctx, tx, core.Scope{ProjectID: p, PrincipalID: "service-test"},
			"old-quiet-coordinator", scout, "Quiet coordinator merge", inbox.NoticeQueuedMerge, "develop", 41, "", true); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `UPDATE inbox_messages SET created_at=? WHERE project_id=? AND body='Quiet coordinator merge'`, old, p)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if quiet := backlog(manager, "BenDesktop", 200); len(quiet.Items) != 0 {
		t.Fatalf("quiet-only inbox woke the host on restart: %+v", quiet)
	}
	if quiet := feed(p, manager, "BenDesktop", resumed.NextCursor, 10, 200); len(quiet.Items) != 0 {
		t.Fatalf("quiet notice reached host arrivals: %+v", quiet)
	}
	msg("discard-on-clear", scout)
	progressOK(t, a.call("DELETE", location(scout), writer, "clear-host", struct{}{}), 200)
	check("BenDesktop", generation, 404)
	claim(manager, scout, "reclaim-host", "BenDesktop", "01a1fb81-dc7a-7f33-bdee-000000000001", true, 200)
	check("BenDesktop", generation, 404)
	msg("after-reclaim", scout)
	reclaimed := feed(p, manager, "BenDesktop", paused.NextCursor, 10, 200)
	if len(reclaimed.Items) != 1 || reclaimed.Items[0].ClaimGeneration <= generation {
		t.Fatalf("reclaim delivered old attention: %+v", reclaimed)
	}
	check("BenDesktop", reclaimed.Items[0].ClaimGeneration, 200)
	claim(writer, scout, "move-chat", "BenDesktop", "01a1fb81-dc7a-7f33-bdee-000000000004", false, 200)
	check("BenDesktop", reclaimed.Items[0].ClaimGeneration, 404)
	retiring := a.createWorker(p, "Disposable")
	claim(manager, retiring, "enroll-retired", "BenDesktop", "01a1fb81-dc7a-7f33-bdee-000000000005", true, 200)
	retiringMsg := msg("retiring", retiring)
	retiringPage := feed(p, manager, "BenDesktop", reclaimed.NextCursor, 10, 200)
	if len(retiringPage.Items) != 1 || retiringPage.Items[0].WorkerID != retiring {
		t.Fatalf("retiring worker initially missing: %+v", retiringPage)
	}
	progressOK(t, a.callWorker("POST", base+"/messages/"+retiringMsg+"/ack", manager, retiring, "ack-before-retire", struct{}{}), 200)
	progressOK(t, a.callWorker("POST", base+"/workers/"+retiring+"/retire", manager, dispatch, "retire-host", struct{}{}), 200)
	progressOK(t, a.call("GET", base+"/wake/claims/"+retiring+"?host=BenDesktop&generation="+strconv.FormatInt(retiringPage.Items[0].ClaimGeneration, 10), manager, "", nil), 404)
	if retired := feed(p, manager, "BenDesktop", reclaimed.NextCursor, 10, 200); len(retired.Items) != 0 {
		t.Fatalf("retired worker appeared %+v", retired)
	}
	claim(manager, scout, "enroll-health", "BenDesktop", "01a1fb81-dc7a-7f33-bdee-000000000006", true, 200)
	origin := a.createWorker(p, "Notice origin")
	claim(manager, origin, "enroll-health-origin", "BenDesktop", "01a1fb81-dc7a-7f33-bdee-000000000007", true, 200)
	healthHead := feed(p, manager, "BenDesktop", "", 10, 200)
	publish := func(key string) {
		t.Helper()
		if err := a.store.BackgroundWrite(t.Context(), func(ctx context.Context, tx *sql.Tx) error {
			_, err := inbox.PublishHealthNotice(ctx, tx, core.Scope{ProjectID: p, PrincipalID: "service-health"}, key, origin, "Health update", "health_issue_synthetic", true)
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	publish("first-health")
	initialHealth := feed(p, manager, "BenDesktop", healthHead.NextCursor, 10, 200)
	if len(initialHealth.Items) != 1 || initialHealth.Items[0].WorkerID != origin {
		t.Fatalf("live Controller notice missing: %+v", initialHealth)
	}
	publish("new-health")
	currentHealth := feed(p, manager, "BenDesktop", healthHead.NextCursor, 10, 200)
	if len(currentHealth.Items) != 1 || currentHealth.Items[0].WorkerID != origin || currentHealth.Items[0].Sequence <= initialHealth.Items[0].Sequence {
		t.Fatalf("expected only the newer Controller notice: %+v", currentHealth)
	}
	progressOK(t, a.callWorker("POST", base+"/workers/"+origin+"/retire", manager, scout, "forward-health-on-retire", struct{}{}), 200)
	forwarded := feed(p, manager, "BenDesktop", currentHealth.NextCursor, 10, 200)
	if len(forwarded.Items) != 2 || forwarded.Items[0].WorkerID != scout || forwarded.Items[1].WorkerID != scout ||
		forwarded.Items[0].EventType != "message.sent" || forwarded.Items[1].EventType != "message.sent" {
		t.Fatalf("retirement should forward both retained notices: %+v", forwarded)
	}
	// The project keeps another manager, so this login can lose the permission.
	spare := sha256.Sum256([]byte("another-manager"))
	progressOK(t, a.call("POST", base+"/credentials", a.admin, "another-manager-grant", map[string]any{"token_sha256": hex.EncodeToString(spare[:]), "permissions": []string{"read", "write", "manage"}}), 200)
	progressOK(t, a.call("PUT", base+"/credentials/"+credential.ID, a.admin, "remove-manager", map[string]any{"expected_permissions": permissions, "permissions": []string{"read", "write"}}), 200)
	feed(p, manager, "BenDesktop", reclaimed.NextCursor, 10, 403)
}

// The host feed arrives over the same persistent event stream as worker
// feeds: a commit hint delivers the enrolled worker's attention with no
// polling, and other workers' messages advance nothing.
func TestHostWakeStreamDeliversOnCommit(t *testing.T) {
	a, p, writer, scout, dispatch, _, _ := primaryFixture(t)
	if err := inbox.EnsureSchema(t.Context(), a.store); err != nil {
		t.Fatal(err)
	}
	inbox.Register(a.mux, a.store)
	server.RegisterMessageStream(a.mux, a.store, t.Context())
	manager := "wake-stream-operator"
	base := "/api/v1/projects/" + p
	hash := sha256.Sum256([]byte(manager))
	progressOK(t, a.call("POST", base+"/credentials", a.admin, "wake-stream-grant", map[string]any{"token_sha256": hex.EncodeToString(hash[:]), "permissions": []string{"read", "write", "manage"}}), 200)
	location := base + "/workers/" + scout + "/wake-location"
	progressOK(t, a.callWorker("PUT", location, manager, scout, "self", map[string]any{"kind": "codex", "host": "BenDesktop", "target": "01a1fb81-dc7a-7f33-bdee-000000000001"}), 200)
	progressOK(t, a.callWorker("PUT", location, manager, dispatch, "enroll", map[string]any{"kind": "codex", "host": "BenDesktop", "target": "01a1fb81-dc7a-7f33-bdee-000000000001", "host_wake": true}), 200)
	head := a.call("GET", base+"/wake/attention?host=BenDesktop", manager, "", nil)
	progressOK(t, head, 200)
	var snapshot client.HostWakeAttentionPage
	decodeResponse(t, head, &snapshot)

	httpServer := httptest.NewServer(a.mux)
	defer httpServer.Close()
	request, err := http.NewRequestWithContext(t.Context(), "GET", httpServer.URL+base+"/message-events/stream?host=bendesktop&cursor="+url.QueryEscape(snapshot.NextCursor), nil)
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Authorization", "Bearer "+manager)
	request.Header.Set("Accept", "text/event-stream")
	request.Header.Set("X-FC-Host-Wake-Job-IDs", "1")
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	if response.StatusCode != 200 || !strings.HasPrefix(response.Header.Get("Content-Type"), "text/event-stream") {
		t.Fatal(response.Status, response.Header)
	}
	frames := make(chan client.HostWakeAttentionPage, 8)
	go func() {
		reader := bufio.NewScanner(response.Body)
		event := ""
		for reader.Scan() {
			line := reader.Text()
			if strings.HasPrefix(line, "event: ") {
				event = strings.TrimPrefix(line, "event: ")
			}
			if strings.HasPrefix(line, "data: ") && event == "host-wake" {
				var page client.HostWakeAttentionPage
				if json.Unmarshal([]byte(strings.TrimPrefix(line, "data: ")), &page) == nil {
					frames <- page
				}
			}
		}
		close(frames)
	}()
	next := func() client.HostWakeAttentionPage {
		t.Helper()
		select {
		case page := <-frames:
			return page
		case <-time.After(5 * time.Second):
			t.Fatal("no host wake frame")
		}
		return client.HostWakeAttentionPage{}
	}
	if initial := next(); len(initial.Items) != 0 {
		t.Fatalf("initial frame replayed: %+v", initial)
	}
	// Another worker's message is not this host's attention: at most it
	// advances the cursor.
	progressOK(t, a.callWorker("POST", base+"/messages", writer, scout, "other", map[string]any{"recipient_worker_id": dispatch, "body": "private-other"}), 201)
	progressOK(t, a.callWorker("POST", base+"/messages", writer, dispatch, "eligible", map[string]any{"recipient_worker_id": scout, "body": "private-eligible"}), 201)
	// Pages that only advance the cursor (the other message) carry no items.
	got := next()
	for len(got.Items) == 0 {
		got = next()
	}
	if len(got.Items) != 1 || got.Items[0].WorkerID != scout || got.Items[0].EventType != "message.sent" || got.Items[0].Target != "01a1fb81-dc7a-7f33-bdee-000000000001" || got.Items[0].JobID != "" {
		t.Fatalf("stream page %+v", got)
	}
	job := a.callWorker("POST", base+"/jobs", writer, dispatch, "ready-job-on-stream", map[string]any{"worker_id": scout, "title": "Private ready job"})
	progressOK(t, job, 201)
	var ready receipt
	decodeResponse(t, job, &ready)
	got = next()
	if len(got.Items) != 1 || got.Items[0].WorkerID != scout || got.Items[0].EventType != "job.ready" || got.Items[0].JobID == "" || got.Items[0].JobID != ready.ID {
		t.Fatalf("stream did not bind the exact ready job: %+v", got)
	}

}

func TestHostWakeFiltersObsoleteJobsBeforePaging(t *testing.T) {
	a, project, writer, scout, dispatch, _, _ := primaryFixture(t)
	ctx := t.Context()
	if err := inbox.EnsureSchema(ctx, a.store); err != nil {
		t.Fatal(err)
	}
	inbox.Register(a.mux, a.store)
	base := "/api/v1/projects/" + project
	progressOK(t, a.callWorker("PUT", base+"/workers/"+scout+"/wake-location", writer, scout, "wake-active-test-claim",
		map[string]any{"kind": "codex", "host": "FixtureHost", "target": "01a1fb81-dc7a-7f33-bdee-000000000008"}), 200)
	feed := func(cursor string) client.HostWakeAttentionPage {
		t.Helper()
		r := a.call("GET", base+"/wake/attention?host=FixtureHost&limit=1&cursor="+url.QueryEscape(cursor), a.admin, "", nil)
		progressOK(t, r, 200)
		var page client.HostWakeAttentionPage
		decodeResponse(t, r, &page)
		if page.NextCursor == "" {
			t.Fatal("host feed omitted cursor")
		}
		return page
	}
	initial := feed("")
	if len(initial.Items) != 0 || initial.HasMore {
		t.Fatalf("initial feed replayed old entries: %+v", initial)
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	if err := a.store.BackgroundWrite(ctx, func(ctx context.Context, tx *sql.Tx) error {
		// A history of earlier legitimate readiness now belongs to completed
		// jobs or jobs transferred to another worker. It exceeds a full page.
		for i := 0; i < 128; i++ {
			id := fmt.Sprintf("job_%032x", i)
			owner, state := scout, "completed"
			if i%2 == 0 {
				owner, state = dispatch, "active"
			}
			if _, err := tx.ExecContext(ctx, `INSERT INTO jobs(project_id,id,title,brief,worker_id,status,revision,created_at,updated_at)
 VALUES(?,?,'Fixture work','',?,?,2,?,?)`, project, id, owner, state, now, now); err != nil {
				return err
			}
			if err := core.AppendEvent(ctx, tx, core.Scope{ProjectID: project, PrincipalID: "service-test"}, "job.ready", id, 1,
				map[string]string{"recipient_worker_id": scout}); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	progressOK(t, a.callWorker("POST", base+"/messages", writer, dispatch, "wake-active-test-message",
		map[string]any{"recipient_worker_id": scout, "body": "Ordinary live message"}), 201)
	progressOK(t, a.callWorker("POST", base+"/jobs", writer, dispatch, "wake-active-test-job",
		map[string]any{"worker_id": scout, "title": "Ordinary live job"}), 201)
	page1 := feed(initial.NextCursor)
	if len(page1.Items) != 1 || !page1.HasMore || page1.Items[0].EventType != "message.sent" || page1.Items[0].WorkerID != scout {
		t.Fatalf("obsolete jobs delayed the first page or hid live inbox coverage: %+v", page1)
	}
	page2 := feed(page1.NextCursor)
	if len(page2.Items) != 1 || page2.HasMore || page2.Items[0].EventType != "job.ready" || page2.Items[0].WorkerID != scout ||
		page2.Items[0].Sequence <= page1.Items[0].Sequence || page2.Items[0].JobID != "" {
		t.Fatalf("live job order or legacy response changed: %+v", page2)
	}
	if page := feed(page2.NextCursor); len(page.Items) != 0 || page.HasMore {
		t.Fatalf("legacy cursor replayed entries: %+v", page)
	}
}

// Pausing asks a working chat to finish up, through a feed that otherwise holds
// everything for a paused worker. Resuming brings the waiting work back.
func TestPauseAndResumeReachTheWakeFeed(t *testing.T) {
	a, p, writer, scout, dispatch, _, _ := primaryFixture(t)
	if err := inbox.EnsureSchema(t.Context(), a.store); err != nil {
		t.Fatal(err)
	}
	inbox.Register(a.mux, a.store)
	base := "/api/v1/projects/" + p
	progressOK(t, a.callWorker("PUT", base+"/workers/"+scout+"/wake-location", writer, scout, "claim", map[string]any{"kind": "codex", "host": "desk", "target": "01a1fb81-dc7a-7f33-bdee-000000000001"}), 200)
	feed := func(cursor string, optIn bool) (kinds []string, next string) {
		t.Helper()
		request := httptest.NewRequest("GET", base+"/wake/attention?host=desk&cursor="+url.QueryEscape(cursor), nil)
		request.Header.Set("Authorization", "Bearer "+a.admin)
		if optIn {
			request.Header.Set(core.WakePauseHeader, "1")
		}
		response := httptest.NewRecorder()
		a.mux.ServeHTTP(response, request)
		progressOK(t, response, 200)
		var page client.HostWakeAttentionPage
		decodeResponse(t, response, &page)
		for _, item := range page.Items {
			if item.WorkerID != scout {
				t.Fatalf("unexpected worker: %+v", item)
			}
			kinds = append(kinds, item.EventType)
		}
		return kinds, page.NextCursor
	}
	expect := func(step, cursor string, optIn bool, want ...string) string {
		t.Helper()
		got, next := feed(cursor, optIn)
		if strings.Join(got, ",") != strings.Join(want, ",") {
			t.Fatalf("%s: got %v, want %v", step, got, want)
		}
		return next
	}
	pause := func(actor string, revision int64, paused bool, reason string) {
		t.Helper()
		progressOK(t, a.callWorker("PUT", pausePath(p, scout), writer, actor, "pause-"+strconv.FormatInt(revision, 10), pauseRequest(revision, paused, reason)), 200)
	}
	_, cursor := feed("", true)

	pause(dispatch, 0, true, "Saving credits")
	expect("older helper", cursor, false)
	cursor = expect("pause", cursor, true, "worker.pause_requested")
	pause(dispatch, 1, true, "New reason")
	progressOK(t, a.callWorker("POST", base+"/messages", writer, dispatch, "waits", map[string]any{"recipient_worker_id": scout, "body": "later"}), 201)
	progressOK(t, a.callWorker("POST", base+"/jobs", writer, dispatch, "job-waits", map[string]any{"worker_id": scout, "title": "Later"}), 201)
	cursor = expect("while paused", cursor, true)
	pause(dispatch, 2, false, "")
	expect("resume, older helper", cursor, false, "job.ready")
	cursor = expect("resume", cursor, true, "worker.resumed", "job.ready")

	pause(scout, 3, true, "")
	cursor = expect("own pause", cursor, true)
	pause(scout, 4, false, "")
	cursor = expect("own resume", cursor, true, "worker.resumed")

	// A pause that ended before the helper looked asks nothing.
	pause(dispatch, 5, true, "")
	pause(dispatch, 6, false, "")
	expect("short pause", cursor, true, "worker.resumed", "job.ready")
}

// The cursor follows claims, even when none of the first hundred needs a wake.
func TestHostWakeBacklogContinuesAfterQuietClaims(t *testing.T) {
	a, project, _, scout, _, _, _ := primaryFixture(t)
	if err := inbox.EnsureSchema(t.Context(), a.store); err != nil {
		t.Fatal(err)
	}
	db := a.store.DB()
	if _, err := db.Exec(`WITH RECURSIVE seq(n) AS (VALUES(1) UNION ALL SELECT n+1 FROM seq WHERE n<100)
 INSERT INTO workers SELECT ?,printf('quiet_%03d',n),printf('Quiet %d',n) FROM seq`, project); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO worker_wake_locations
 SELECT project_id,id,1,'codex','desktop',id,'actor',id,'2026-01-01T00:00:00Z' FROM workers WHERE project_id=? AND (id GLOB 'quiet_*' OR id=?)`, project, scout); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO worker_host_wake_claims SELECT project_id,worker_id,1 FROM worker_wake_locations WHERE project_id=?`, project); err != nil {
		t.Fatal(err)
	}
	if err := a.store.BackgroundWrite(t.Context(), func(ctx context.Context, tx *sql.Tx) error {
		_, err := inbox.PublishControllerMessage(ctx, tx, core.Scope{ProjectID: project, PrincipalID: "service-lifecycle-sync"}, "wake-after-page", scout, "Older message")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("UPDATE inbox_messages SET created_at=? WHERE project_id=?", time.Now().Add(-2*time.Hour).UTC().Format(time.RFC3339Nano), project); err != nil {
		t.Fatal(err)
	}
	read := func(after string) client.HostWakeBacklogPage {
		t.Helper()
		r := a.call("GET", "/api/v1/projects/"+project+"/wake/backlog?host=desktop&after="+after, a.admin, "", nil)
		progressOK(t, r, 200)
		var page client.HostWakeBacklogPage
		decodeResponse(t, r, &page)
		return page
	}
	first := read("")
	if len(first.Items) != 0 || first.NextAfter != "quiet_100" {
		t.Fatalf("quiet claims: %+v", first)
	}
	if next := read(first.NextAfter); len(next.Items) != 1 || next.Items[0].WorkerID != scout || next.NextAfter != "" {
		t.Fatalf("next claims: %+v", next)
	}
}
