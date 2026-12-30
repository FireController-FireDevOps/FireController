//go:build packaged_smoke && linux

package packagedsmoke

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestPackagedEditorialBrowserSmoke(t *testing.T) {
	started := time.Now()
	in := packagedBrowserInput(t, "editorial browser", 45*time.Second)
	ctx, private, binary, node, hash := in.ctx, in.private, in.binary, in.node, in.hash
	var external atomic.Int64
	deny := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { external.Add(1); w.WriteHeader(502) }))
	defer deny.Close()
	browserDeny := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(502) }))
	defer browserDeny.Close()
	env := []string{"HOME=" + private, "USERPROFILE=" + private, "TMPDIR=" + private, "PATH=", "HTTP_PROXY=" + deny.URL, "HTTPS_PROXY=" + deny.URL, "NO_PROXY=127.0.0.1,localhost"}
	data := filepath.Join(private, "data")
	bootstrap := startDaemon(t, ctx, binary, data, env)
	health(t, ctx, bootstrap.address)
	adminBytes, err := os.ReadFile(filepath.Join(data, "bootstrap-admin.token"))
	if err != nil || len(bytes.TrimSpace(adminBytes)) == 0 {
		t.Fatal("private editorial browser admin credential unavailable")
	}
	bootstrap.stop(t)
	project, worker, otherWorker, _ := seedAccess(t, ctx, data, bootstrap.instance, strings.TrimSpace(string(adminBytes)), private)
	credential := seedBrowserReadOnlyCredential(t, ctx, data, bootstrap.instance, project, strings.TrimSpace(string(adminBytes)), private)
	daemon := startDaemon(t, ctx, binary, data, env)
	if daemon.instance != bootstrap.instance {
		t.Fatal("editorial browser fixture identity changed")
	}
	health(t, ctx, daemon.address)
	// Observe the actual daemon requests as well as browser events: owning a
	// response must not add a second GET or forward the anonymous cookie sentinel.
	// The existing sign-out probe contributes one unpublished-location GET before
	// the anonymous context asks what visitors can open, then reads the page's
	// text and its live updates.
	target, _ := url.Parse("http://" + daemon.address)
	proxy := httputil.NewSingleHostReverseProxy(target)
	proxy.FlushInterval = -1
	var publicWireReads, publicWirePrivate atomic.Int64
	gateway := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/api/v1/public/") {
			publicWireReads.Add(1)
			for _, header := range []string{"Authorization", "Cookie", "X-FC-Browser-Session", "X-FC-Worker", "X-FC-Instance"} {
				if r.Header.Get(header) != "" {
					publicWirePrivate.Add(1)
				}
			}
		}
		proxy.ServeHTTP(w, r)
	}))
	t.Cleanup(func() { gateway.CloseClientConnections(); gateway.Close() })
	executable, env := playwrightEnvironment(t, env)
	config := map[string]string{"origin": gateway.URL, "project": project, "worker": worker, "other_worker": otherWorker, "instance": daemon.instance, "admin_file": filepath.Join(data, "bootstrap-admin.token"), "credential_file": credential, "executable": executable, "proxy": browserDeny.URL}
	if directory := browserProofDirectory(t); directory != "" {
		config["diagnostic_directory"] = directory
	}
	raw, err := json.Marshal(config)
	if err != nil {
		t.Fatal("private editorial browser configuration unavailable")
	}
	configFile := filepath.Join(private, "editorial-browser.json")
	if os.WriteFile(configFile, raw, 0600) != nil {
		t.Fatal("private editorial browser configuration unavailable")
	}
	script, _ := filepath.Abs("editorial_browser.mjs")
	// The owned driver can detach Chromium; a process-group join alone is
	// not proof that all of its descendants are gone.
	command, finish, err := editorialDriverCommand(ctx, env, node, script, configFile)
	if err != nil {
		t.Fatal("editorial browser supervisor unavailable")
	}
	defer finish()
	output, stderr := &boundedOutput{}, &boundedOutput{}
	command.Stdout, command.Stderr = output, stderr
	err = command.Run()
	if command.ProcessState != nil && command.ProcessState.ExitCode() == editorialTimeoutExit {
		t.Fatal("packaged editorial browser workload exceeded 45 seconds; owned processes joined")
	}
	if ctx.Err() != nil {
		t.Fatal("packaged editorial browser workload exceeded 45 seconds without verified supervisor cleanup")
	}
	if err != nil || stderr.len() != 0 || output.len() > 64<<10 {
		for _, line := range bytes.Split(bytes.TrimSpace(output.bytes()), []byte("\n")) {
			var failure struct{ State, Phase, Checkpoint string }
			if json.Unmarshal(line, &failure) == nil && failure.State == "FAIL" && (failure.Phase == "configuration" || failure.Phase == "connect" || failure.Phase == "project-editorial" || failure.Phase == "public-editorial") {
				switch failure.Checkpoint {
				case "", "connect-form", "ordered-content", "canvas-markdown", "layout-1440", "layout-390", "layout-320", "section-anchor-1440", "section-anchor-390", "section-anchor-320", "live-update", "mounted-editorial-overlap", "mounted-editorial-pending-reinvalidation", "mounted-editorial-cursorless-retry", "closed-catalogue", "catalogue-detail", "disconnect", "publication-fixture", "public-content", "public-heading", "public-snapshot", "public-order", "public-markdown", "public-links", "public-privacy", "public-layout-1440", "public-layout-390", "public-layout-320":
					t.Logf("editorial safe failure phase=%s checkpoint=%s", failure.Phase, failure.Checkpoint)
				}
			}
		}
		t.Fatalf("packaged editorial browser failed; raw output withheld to protect fixture credentials")
	}
	lines := bytes.Split(bytes.TrimSpace(output.bytes()), []byte("\n"))
	var result struct {
		State                    string `json:"state"`
		EditorialReads           int    `json:"editorial_reads"`
		CompactReads             int    `json:"compact_reads"`
		IndividualReads          int    `json:"individual_reads"`
		External                 int    `json:"external_page_requests"`
		FixtureEntries           int    `json:"fixture_entries"`
		SessionPosts             int    `json:"session_posts"`
		SessionDeletes           int    `json:"session_deletes"`
		DomainWrites             int    `json:"domain_writes"`
		Errors                   int    `json:"errors"`
		PublicationCalls         int    `json:"publication_fixture_calls"`
		AppearanceCalls          int    `json:"appearance_fixture_calls"`
		PublicReads              int    `json:"public_reads"`
		PublicSnapshots          int    `json:"public_snapshots"`
		PublicHistory            int    `json:"public_history"`
		PublicPrivateRequests    int    `json:"public_private_requests"`
		PublicWrites             int    `json:"public_writes"`
		PublicErrors             int    `json:"public_errors"`
		OwnedSnapshotBodies      int    `json:"owned_snapshot_bodies"`
		RetiredSnapshotHandles   int    `json:"retired_snapshot_handles"`
		RetiredSnapshotBodyReads int    `json:"retired_snapshot_body_reads"`
	}
	if len(lines) != 3 || !editorialShutdownConfirmed(lines[1]) || json.Unmarshal(lines[2], &result) != nil || result.State != "PASS" || result.EditorialReads < 2 || result.CompactReads != 1 || result.IndividualReads != 1 || result.External != 0 || result.FixtureEntries != 4 || result.SessionPosts != 1 || result.SessionDeletes != 1 || result.DomainWrites != 0 || result.Errors != 0 || result.AppearanceCalls != 1 || result.PublicationCalls != 5 || result.PublicReads != 3 || result.PublicSnapshots != 1 || result.PublicHistory != 0 || result.PublicPrivateRequests != 0 || result.PublicWrites != 0 || result.PublicErrors != 0 {
		t.Fatalf("invalid editorial browser result: editorial=%d compact=%d individual=%d external=%d entries=%d", result.EditorialReads, result.CompactReads, result.IndividualReads, result.External, result.FixtureEntries)
	}
	if result.OwnedSnapshotBodies != 1 || result.RetiredSnapshotHandles != 1 || result.RetiredSnapshotBodyReads != 0 || publicWireReads.Load() != 4 || publicWirePrivate.Load() != 0 {
		t.Fatalf("editorial response ownership changed body lifetime, public GET count or anonymous transport: owned=%d retired=%d borrowed=%d wire_reads=%d private_headers=%d", result.OwnedSnapshotBodies, result.RetiredSnapshotHandles, result.RetiredSnapshotBodyReads, publicWireReads.Load(), publicWirePrivate.Load())
	}
	daemon.stop(t)
	if external.Load() != 0 {
		t.Fatal("editorial browser smoke attempted external HTTP")
	}
	if binaryHash(t, binary) != hash {
		t.Fatal("editorial browser smoke changed fcd")
	}
	t.Logf("packaged editorial browser passed: elapsed=%s editorial_reads=%d compact_reads=%d individual_reads=%d external_http=0 browser_domain_writes=0 browser_errors=0 session_posts=1 session_deletes=1 fixture_entries=%d appearance_fixture_calls=1 publication_fixture_calls=5 public_reads=3 public_snapshots=1 public_history=0 public_private_requests=0 public_writes=0 public_errors=0 owned_snapshot_bodies=1 retired_cdp_handles=1 retired_body_reads=0 wire_public_gets=4 wire_private_headers=0 viewports=1440,390,320", time.Since(started).Round(time.Millisecond), result.EditorialReads, result.CompactReads, result.IndividualReads, result.FixtureEntries)
}

// Marker verifies successful explicit browser/server closure, not a PID or
// permission to signal anything. The supervisor separately verifies reaping.
func editorialShutdownConfirmed(line []byte) bool {
	return bytes.Equal(line, []byte(`{"event":"browser_shutdown_confirmed"}`))
}

func TestEditorialShutdownMarkerAcceptsOnlyExactRecord(t *testing.T) {
	if !editorialShutdownConfirmed([]byte(`{"event":"browser_shutdown_confirmed"}`)) ||
		editorialShutdownConfirmed([]byte(`{"event":"browser_shutdown_confirmed","extra":true}`)) ||
		editorialShutdownConfirmed([]byte(`{"event":"browser_started"}`)) {
		t.Fatal("editorial browser shutdown proof changed")
	}
}
