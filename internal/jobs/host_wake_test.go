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
	"strings"
	"testing"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/client"
	"github.com/FireController-FireDevOps/FireController/internal/core"
	"github.com/FireController-FireDevOps/FireController/internal/inbox"
	"github.com/FireController-FireDevOps/FireController/internal/jobs"
)

func grantWakeConnector(t *testing.T, a *testAPI, project, worker, token string) string {
	t.Helper()
	digest := sha256.Sum256([]byte(token))
	progressOK(t, a.call("POST", "/api/v1/projects/"+project+"/credentials", a.admin, "wake-grant-"+token, map[string]any{
		"token_sha256":        hex.EncodeToString(digest[:]),
		"permissions":         []string{"read", "write"},
		"connector_worker_id": worker,
	}), 200)
	return token
}

func approveTestWake(t *testing.T, a *testAPI, base, worker, token, key string, host, target string) {
	t.Helper()
	r := a.callWorker("GET", base+"/workers/"+worker+"/wake-location", token, worker, "", nil)
	progressOK(t, r, 200)
	var location struct {
		Revision        int64 `json:"revision"`
		ClaimGeneration int64 `json:"claim_generation"`
	}
	decodeResponse(t, r, &location)
	progressOK(t, a.call("PUT", base+"/wake/approvals/"+worker, a.admin, key, map[string]any{
		"expected_revision": location.Revision, "expected_claim_generation": location.ClaimGeneration, "host": host, "target": target,
	}), 200)
}

func TestCodexHostWakeOnlyCurrentSelfClaimWithLiveAttention(t *testing.T) {
	a, p, writer, scout, dispatch, _, _ := primaryFixture(t)
	if err := inbox.EnsureSchema(t.Context(), a.store); err != nil {
		t.Fatal(err)
	}
	inbox.Register(a.mux, a.store)
	const manager = "wake-operator"
	a.grant(p, manager, "read", "write", "manage")
	scoutCredential := grantWakeConnector(t, a, p, scout, "scout-bound-wake")
	base := "/api/v1/projects/" + p
	location := func(worker string) string { return base + "/workers/" + worker + "/wake-location" }
	self := func(key, host, target string) {
		progressOK(t, a.callWorker("PUT", location(scout), scoutCredential, scout, key, map[string]string{"kind": "codex", "host": host, "target": target}), 200)
	}
	self("scout-claim", "BenDesktop", "scout-thread")
	pendingLocation := a.callWorker("GET", location(scout), scoutCredential, scout, "", nil)
	progressOK(t, pendingLocation, 200)
	var pending struct {
		HostWake bool `json:"host_wake"`
	}
	decodeResponse(t, pendingLocation, &pending)
	if pending.HostWake {
		t.Fatal("new location must remain pending before operator approval")
	}
	approveTestWake(t, a, base, scout, scoutCredential, "approve-scout", "BenDesktop", "scout-thread")
	progressOK(t, a.callWorker("GET", location(scout), scoutCredential, scout, "", nil), 200)
	progressOK(t, a.callWorker("PUT", location(scout), manager, dispatch, "peer-claim", map[string]string{"kind": "codex", "host": "BenDesktop", "target": "not-scout"}), 403)
	progressOK(t, a.callWorker("DELETE", location(scout), manager, dispatch, "peer-clear", struct{}{}), 403)
	progressOK(t, a.callWorker("GET", location(scout), manager, dispatch, "", nil), 403)
	progressOK(t, a.callWorker("PUT", location(dispatch), grantWakeConnector(t, a, p, dispatch, "dispatch-bound-wake"), dispatch, "other-claim", map[string]string{"kind": "codex", "host": "OtherHost", "target": "other-thread"}), 200)
	msg := func(key string) string {
		t.Helper()
		r := a.callWorker("POST", base+"/messages", writer, dispatch, key, map[string]any{"recipient_worker_id": scout, "body": "private-note-" + key})
		progressOK(t, r, 201)
		var v receipt
		decodeResponse(t, r, &v)
		return v.ID
	}
	feed := func(project, token, host, cursor string, want int) client.HostWakeAttentionPage {
		t.Helper()
		r := a.call("GET", "/api/v1/projects/"+project+"/wake/attention?host="+host+"&cursor="+url.QueryEscape(cursor), token, "", nil)
		progressOK(t, r, want)
		if want != 200 {
			return client.HostWakeAttentionPage{}
		}
		body := r.Body.String()
		for _, field := range []string{"private-note", "resource_id", "sender", "payload", "conversation"} {
			if strings.Contains(body, field) {
				t.Fatalf("private detail in feed: %s", body)
			}
		}
		var v client.HostWakeAttentionPage
		decodeResponse(t, r, &v)
		if v.NextCursor == "" {
			t.Fatal("empty cursor")
		}
		return v
	}
	check := func(host string, item client.HostWakeAttentionItem, want int) {
		t.Helper()
		path := fmt.Sprintf("%s/wake/claims/%s?host=%s&generation=%d&sequence=%d", base, item.WorkerID, host, item.ClaimGeneration, item.Sequence)
		r := a.call("GET", path, manager, "", nil)
		progressOK(t, r, want)
		if want == 200 {
			var v client.HostWakeClaim
			decodeResponse(t, r, &v)
			if v != item.HostWakeClaim {
				t.Fatalf("wrong live claim: %+v", v)
			}
		}
	}
	msg("backlog")
	head := feed(p, manager, "BENDESKTOP", "", 200)
	if len(head.Items) != 0 || head.HasMore {
		t.Fatalf("initial cursor replayed backlog: %+v", head)
	}
	feed(p, writer, "BenDesktop", head.NextCursor, 403)
	feed(p, manager, "OtherHost", head.NextCursor, 400)
	different := a.createProject("different-scope", "synthetic/different-scope")
	feed(different, a.admin, "BenDesktop", head.NextCursor, 400)
	id := msg("fresh")
	page := feed(p, manager, "BenDesktop", head.NextCursor, 200)
	if len(page.Items) != 1 || page.Items[0].WorkerID != scout || page.Items[0].Target != "scout-thread" || page.Items[0].EventType != "message.sent" {
		t.Fatalf("wrong fresh page %+v", page)
	}
	item := page.Items[0]
	check("BenDesktop", item, 200)
	check("OtherHost", item, 404)
	self("repeat-claim", "BENdesktop", "scout-thread")
	check("BenDesktop", item, 200)
	progressOK(t, a.call("PUT", pausePath(p, scout), writer, "pause-host", pauseRequest(0, true, "Quiet")), 200)
	check("BenDesktop", item, 404)
	pausedID := msg("during pause")
	paused := feed(p, manager, "BenDesktop", page.NextCursor, 200)
	if len(paused.Items) != 0 || paused.HasMore || paused.NextCursor == page.NextCursor {
		t.Fatalf("paused attention leaked or blocked the host cursor: %+v", paused)
	}
	progressOK(t, a.call("PUT", pausePath(p, scout), writer, "resume-host", pauseRequest(1, false, "")), 200)
	check("BenDesktop", item, 200)
	if resumed := feed(p, manager, "BenDesktop", paused.NextCursor, 200); len(resumed.Items) != 0 {
		t.Fatalf("resume backfilled skipped wake notifications: %+v", resumed)
	}
	if pending := feed(p, manager, "BenDesktop", page.NextCursor, 200); len(pending.Items) != 1 || pending.Items[0].WorkerID != scout {
		t.Fatalf("pause incorrectly removed pending attention: %+v", pending)
	}
	progressOK(t, a.callWorker("POST", base+"/messages/"+pausedID+"/ack", writer, scout, "ack-paused-host", map[string]string{"worker_id": scout}), 200)
	progressOK(t, a.callWorker("POST", base+"/messages/"+id+"/ack", writer, scout, "ack-host", map[string]string{"worker_id": scout}), 200)
	check("BenDesktop", item, 404)
	if v := feed(p, manager, "BenDesktop", head.NextCursor, 200); len(v.Items) != 0 {
		t.Fatalf("acknowledged item returned %+v", v)
	}
	publishHealth := func(key string) string {
		t.Helper()
		var id string
		if err := a.store.BackgroundWrite(t.Context(), func(ctx context.Context, tx *sql.Tx) error {
			var err error
			id, err = inbox.PublishHealthNotice(ctx, tx, core.Scope{ProjectID: p, PrincipalID: "service-health"}, key, scout, "Health notice", "health_issue_synthetic", true)
			return err
		}); err != nil || id == "" {
			t.Fatalf("publish ordinary health notice: %q %v", id, err)
		}
		return id
	}
	publishHealth("initial-health")
	prior := feed(p, manager, "BenDesktop", page.NextCursor, 200)
	if len(prior.Items) != 1 {
		t.Fatalf("initial health attention not present: %+v", prior)
	}
	check("BenDesktop", prior.Items[0], 200)
	currentHealth := publishHealth("current-health")
	latest := feed(p, manager, "BenDesktop", page.NextCursor, 200)
	if len(latest.Items) != 1 || latest.Items[0].Sequence <= prior.Items[0].Sequence {
		t.Fatalf("expected only current health attention: %+v", latest)
	}
	check("BenDesktop", prior.Items[0], 404)
	check("BenDesktop", latest.Items[0], 200)
	progressOK(t, a.callWorker("POST", base+"/messages/"+currentHealth+"/ack", writer, scout, "ack-health", map[string]string{"worker_id": scout}), 200)
	job := a.callWorker("POST", base+"/jobs", writer, dispatch, "host-ready", map[string]any{"worker_id": scout, "title": "Private job", "status": "active"})
	progressOK(t, job, 201)
	var jr receipt
	decodeResponse(t, job, &jr)
	ready := feed(p, manager, "BenDesktop", page.NextCursor, 200)
	if len(ready.Items) != 1 || ready.Items[0].EventType != "job.ready" {
		t.Fatalf("wrong ready page %+v", ready)
	}
	check("BenDesktop", ready.Items[0], 200)
	progressOK(t, a.callWorker("PATCH", base+"/jobs/"+jr.ID, writer, dispatch, "host-done", map[string]any{"expected_revision": 1, "status": "completed"}), 200)
	check("BenDesktop", ready.Items[0], 404)
	msg("retained-before-move")
	self("new-claim", "BenDesktop", "moved-thread")
	if pending := feed(p, manager, "BenDesktop", ready.NextCursor, 200); len(pending.Items) != 0 {
		t.Fatalf("changed destination was eligible before operator approval: %+v", pending)
	}
	approveTestWake(t, a, base, scout, scoutCredential, "approve-move", "BenDesktop", "moved-thread")
	msg("retained-after-move")
	moved := feed(p, manager, "BenDesktop", ready.NextCursor, 200)
	if len(moved.Items) != 1 || moved.Items[0].Target != "moved-thread" || moved.Items[0].ClaimGeneration <= item.ClaimGeneration {
		t.Fatalf("prior generation replayed %+v", moved)
	}
	check("BenDesktop", moved.Items[0], 200)
	progressOK(t, a.callWorker("DELETE", location(scout), scoutCredential, scout, "clear-host", struct{}{}), 200)
	check("BenDesktop", moved.Items[0], 404)
}

func TestHostWakeStreamDeliversOnCommit(t *testing.T) {
	a, p, writer, scout, dispatch, _, _ := primaryFixture(t)
	if err := inbox.EnsureSchema(t.Context(), a.store); err != nil {
		t.Fatal(err)
	}
	inbox.Register(a.mux, a.store)
	jobs.RegisterHostWakeStream(a.mux, a.store, t.Context())
	manager := "wake-stream-operator"
	base := "/api/v1/projects/" + p
	a.grant(p, manager, "read", "write", "manage")
	scoutCredential := grantWakeConnector(t, a, p, scout, "stream-scout-bound-wake")
	location := base + "/workers/" + scout + "/wake-location"
	progressOK(t, a.callWorker("PUT", location, scoutCredential, scout, "self", map[string]any{"kind": "codex", "host": "BenDesktop", "target": "test-thread"}), 200)
	approveTestWake(t, a, base, scout, scoutCredential, "approve-stream", "BenDesktop", "test-thread")
	head := a.call("GET", base+"/wake/attention?host=BenDesktop", manager, "", nil)
	progressOK(t, head, 200)
	var snapshot client.HostWakeAttentionPage
	decodeResponse(t, head, &snapshot)

	httpServer := httptest.NewServer(a.mux)
	defer httpServer.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	request, err := http.NewRequestWithContext(ctx, "GET", httpServer.URL+base+"/wake/attention/stream?host=bendesktop&cursor="+url.QueryEscape(snapshot.NextCursor), nil)
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Authorization", "Bearer "+manager)
	request.Header.Set("Accept", "text/event-stream")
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
		defer close(frames)
		reader := bufio.NewScanner(response.Body)
		var event string
		var data strings.Builder
		for reader.Scan() {
			line := reader.Text()
			if line == "" {
				var page client.HostWakeAttentionPage
				if event == "host-wake" && data.Len() != 0 && json.Unmarshal([]byte(data.String()), &page) == nil {
					select {
					case frames <- page:
					case <-ctx.Done():
						return
					}
				}
				event = ""
				data.Reset()
				continue
			}
			field, value, _ := strings.Cut(line, ":")
			value = strings.TrimPrefix(value, " ")
			switch field {
			case "event":
				event = value
			case "data":
				data.WriteString(value)
				data.WriteByte('\n')
			}
		}
	}()
	next := func() client.HostWakeAttentionPage {
		t.Helper()
		select {
		case page, ok := <-frames:
			if !ok {
				t.Fatal("host wake stream closed early")
			}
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
	if len(got.Items) != 1 || got.Items[0].WorkerID != scout || got.Items[0].EventType != "message.sent" || got.Items[0].Target != "test-thread" {
		t.Fatalf("stream page %+v", got)
	}
}

func TestHostWakeSnapshotUsesSharedDefaultPageSize(t *testing.T) {
	a, p, writer, scout, dispatch, _, _ := primaryFixture(t)
	if err := inbox.EnsureSchema(t.Context(), a.store); err != nil {
		t.Fatal(err)
	}
	inbox.Register(a.mux, a.store)
	base := "/api/v1/projects/" + p
	credential := grantWakeConnector(t, a, p, scout, "snapshot-page-scout")
	progressOK(t, a.callWorker("PUT", base+"/workers/"+scout+"/wake-location", credential, scout, "page-claim",
		map[string]string{"kind": "codex", "host": "page-host", "target": "ordinary-thread"}), 200)
	approveTestWake(t, a, base, scout, credential, "approve-page", "page-host", "ordinary-thread")
	read := func(query string) client.HostWakeAttentionPage {
		t.Helper()
		response := a.call("GET", base+"/wake/attention?host=page-host"+query, a.admin, "", nil)
		progressOK(t, response, 200)
		var page client.HostWakeAttentionPage
		decodeResponse(t, response, &page)
		return page
	}
	head := read("")
	for i := range 21 {
		key := fmt.Sprintf("page-message-%d", i)
		progressOK(t, a.callWorker("POST", base+"/messages", writer, dispatch, key,
			map[string]any{"recipient_worker_id": scout, "body": "Ordinary attention " + key}), 201)
	}
	query := "&cursor=" + url.QueryEscape(head.NextCursor)
	page := read(query)
	if len(page.Items) != 20 || !page.HasMore {
		t.Fatal("expected the shared 20-item page and continuation")
	}
	explicit := read(query + "&limit=21")
	if len(explicit.Items) != 21 || explicit.HasMore {
		t.Fatal("expected an explicit page limit to remain honored")
	}
	last := read("&cursor=" + url.QueryEscape(page.NextCursor))
	if len(last.Items) != 1 || last.HasMore || last.Items[0].Sequence != explicit.Items[20].Sequence {
		t.Fatal("expected the remaining ordinary event at the next cursor")
	}
}

func TestWakeApprovalCurrentGenerationAndOrdinaryNoOps(t *testing.T) {
	a, project, _, worker, _, _, _ := primaryFixture(t)
	token := grantWakeConnector(t, a, project, worker, "wake-sequence-fixture")
	base := "/api/v1/projects/" + project
	path := base + "/workers/" + worker + "/wake-location"
	body := map[string]string{"kind": "codex", "host": "test-host", "target": "test-thread"}
	claim := func(key string) {
		progressOK(t, a.callWorker("PUT", path, token, worker, key, body), 200)
	}
	read := func() (v client.WakeLocation) {
		r := a.callWorker("GET", path, token, worker, "", nil)
		progressOK(t, r, 200)
		decodeResponse(t, r, &v)
		return
	}
	approve := func(location client.WakeLocation, key string) client.WakeLocationReceipt {
		r := a.call("PUT", base+"/wake/approvals/"+worker, a.admin, key, map[string]any{
			"expected_revision": location.Revision, "expected_claim_generation": location.ClaimGeneration,
			"host": location.Host, "target": location.Target,
		})
		progressOK(t, r, 200)
		var v client.WakeLocationReceipt
		decodeResponse(t, r, &v)
		return v
	}
	claim("claim-one")
	first := read()
	claim("claim-no-op")
	if again := read(); first.ClaimGeneration <= 0 || again.ClaimGeneration != first.ClaimGeneration {
		t.Fatal("identical enrollment did not retain its claim generation")
	}
	receipt := approve(first, "approve-one")
	approved := read()
	replayed := approve(first, "approve-one")
	if receipt.Outcome != "updated" || replayed != receipt {
		t.Fatal("ordinary approval or exact receipt replay failed")
	}
	if again := read(); !again.HostWake || again.ClaimGeneration != approved.ClaimGeneration {
		t.Fatal("exact approval replay changed the stored approved generation")
	}
	if !approved.HostWake || approved.ClaimGeneration <= first.ClaimGeneration || approve(approved, "approve-no-op").Outcome != "unchanged" {
		t.Fatal("ordinary observed approval/no-op did not retain the current fence")
	}
	if again := read(); !again.HostWake || again.ClaimGeneration != approved.ClaimGeneration {
		t.Fatal("approval no-op changed the stored approved generation")
	}
	progressOK(t, a.callWorker("DELETE", path, token, worker, "clear-one", struct{}{}), 200)
	claim("claim-two")
	replacement := read()
	if replacement.HostWake || replacement.ClaimGeneration <= approved.ClaimGeneration || approve(replacement, "approve-two").Outcome != "updated" {
		t.Fatal("fresh enrollment did not advance generation or approve normally")
	}
}

func TestWakeApprovalReusesDestinationAfterOrdinaryRetirement(t *testing.T) {
	a, project, _, _, _, _, _ := primaryFixture(t)
	if err := inbox.EnsureSchema(t.Context(), a.store); err != nil {
		t.Fatal(err)
	}
	base := "/api/v1/projects/" + project
	first := a.createWorker(project, "Retiring wake worker")
	next := a.createWorker(project, "Replacement wake worker")
	const host, target = "fixture-host", "fixture-thread"
	claim := func(worker, label string) string {
		t.Helper()
		token := grantWakeConnector(t, a, project, worker, "wake-bound-"+label)
		progressOK(t, a.callWorker("PUT", base+"/workers/"+worker+"/wake-location", token, worker, "claim-"+label,
			map[string]string{"kind": "codex", "host": host, "target": target}), 200)
		return token
	}
	firstToken := claim(first, "original")
	approveTestWake(t, a, base, first, firstToken, "approve-original", host, target)
	progressOK(t, a.call("POST", base+"/workers/"+first+"/retire", a.admin, "ordinary-wake-retirement", struct{}{}), 200)

	nextToken := claim(next, "replacement")
	approveTestWake(t, a, base, next, nextToken, "approve-after-retirement", host, target)
	r := a.callWorker("GET", base+"/workers/"+next+"/wake-location", nextToken, next, "", nil)
	progressOK(t, r, 200)
	var location client.WakeLocation
	decodeResponse(t, r, &location)
	if !location.HostWake || location.WorkerID != next || location.Host != host || location.Target != target {
		t.Fatal("the exact replacement wake location was not approved")
	}
}

func TestWakeApprovalLayoutRetainsOrdinaryLookupIndex(t *testing.T) {
	a, _, _, _, _, _, _ := primaryFixture(t)
	ctx := t.Context()
	if _, err := a.store.DB().ExecContext(ctx, "CREATE INDEX wake_approval_fixture_lookup ON worker_host_wake_approvals(worker_id)"); err != nil {
		t.Fatal(err)
	}
	if err := jobs.ValidateWakeApprovalLayout(ctx, a.store.DB(), true); err != nil {
		t.Fatal(err)
	}
	if err := jobs.EnsureSchema(ctx, a.store); err != nil {
		t.Fatal(err)
	}
	assertWakeApprovalLookupIndex(t, a.store.DB(), "wake_approval_fixture_lookup")
}

func assertWakeApprovalLookupIndex(t *testing.T, db *sql.DB, name string) {
	t.Helper()
	var found string
	if err := db.QueryRowContext(t.Context(), `SELECT name FROM main.sqlite_schema
 WHERE type='index' AND tbl_name='worker_host_wake_approvals' AND name=?`, name).Scan(&found); err != nil {
		t.Fatalf("expected wake approval index %q after setup: %v", name, err)
	}
}
