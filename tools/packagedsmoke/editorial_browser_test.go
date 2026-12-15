//go:build packaged_smoke && linux

package packagedsmoke

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/benhook1013/FireController/internal/core"
	"github.com/benhook1013/FireController/internal/server"
)

func TestPackagedEditorialBrowserSmoke(t *testing.T) {
	started := time.Now()
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	t.Cleanup(cancel)
	private := privateFixtureDirectory(t)
	if os.Chmod(private, 0700) != nil {
		t.Fatal("private editorial browser fixture unavailable")
	}
	binDir := os.Getenv("FC_SMOKE_BIN_DIR")
	if binDir == "" {
		binDir, _ = filepath.Abs("../../bin")
	}
	if !filepath.IsAbs(binDir) {
		t.Fatal("FC_SMOKE_BIN_DIR must be absolute")
	}
	binary := filepath.Join(binDir, "fcd")
	hash := binaryHash(t, binary)
	t.Logf("editorial browser packaged input fcd sha256=%x", hash)
	defer func() {
		if binaryHash(t, binary) != hash {
			t.Error("editorial browser smoke modified fcd")
		}
	}()
	node, err := exec.LookPath("node")
	if err != nil {
		t.Fatal("Node is required for editorial browser smoke")
	}
	node, err = filepath.Abs(node)
	if err != nil {
		t.Fatal("Node executable unavailable")
	}
	var external atomic.Int64
	deny := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { external.Add(1); w.WriteHeader(502) }))
	defer deny.Close()
	browserDeny := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { external.Add(1); w.WriteHeader(502) }))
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
	executable := os.Getenv("FC_BROWSER_EXECUTABLE")
	if executable != "" {
		if !filepath.IsAbs(executable) {
			t.Fatal("FC_BROWSER_EXECUTABLE must be absolute")
		}
		if info, err := os.Stat(executable); err != nil || !info.Mode().IsRegular() {
			t.Fatal("FC_BROWSER_EXECUTABLE unavailable")
		}
	}
	browserPath := os.Getenv("PLAYWRIGHT_BROWSERS_PATH")
	if browserPath == "" {
		browserPath, err = os.UserCacheDir()
		if err != nil {
			t.Fatal("Playwright browser cache unavailable")
		}
		browserPath = filepath.Join(browserPath, "ms-playwright")
	}
	if !filepath.IsAbs(browserPath) {
		t.Fatal("PLAYWRIGHT_BROWSERS_PATH must be absolute")
	}
	env = append(env, "PLAYWRIGHT_BROWSERS_PATH="+browserPath)
	config := map[string]string{"origin": "http://" + daemon.address, "project": project, "worker": worker, "other_worker": otherWorker, "instance": daemon.instance, "admin_file": filepath.Join(data, "bootstrap-admin.token"), "credential_file": credential, "executable": executable, "proxy": browserDeny.URL}
	if directory := os.Getenv("FC_BROWSER_PROOF_DIR"); directory != "" {
		if !filepath.IsAbs(directory) {
			t.Fatal("FC_BROWSER_PROOF_DIR must be absolute")
		}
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
	command := exec.Command(node, script, configFile)
	command.Env, command.WaitDelay = env, time.Second
	output, stderr := &boundedOutput{}, &boundedOutput{}
	command.Stdout, command.Stderr = output, stderr
	if command.Start() != nil {
		t.Fatal("editorial browser driver could not start")
	}
	done := make(chan error, 1)
	go func() { done <- command.Wait() }()
	joined := false
	defer func() {
		if joined {
			return
		}
		// Signal only the owned child handle. Never signal a recorded
		// Chromium PID or an already reaped process group.
		_ = command.Process.Kill()
		select {
		case <-done:
		case <-time.After(stepTimeout):
			t.Error("owned editorial browser driver did not join")
		}
	}()
	select {
	case err = <-done:
		joined = true
	case <-ctx.Done():
		// Give the driver and Playwright time to close the owned browser.
		_ = command.Process.Signal(syscall.SIGTERM)
		select {
		case <-done:
			joined = true
		case <-time.After(stepTimeout):
		}
		if !joined {
			t.Fatal("packaged editorial browser workload exceeded 45 seconds; driver did not join during shutdown grace")
		}
		confirmed := false
		for _, line := range bytes.Split(bytes.TrimSpace(output.bytes()), []byte("\n")) {
			confirmed = confirmed || editorialShutdownConfirmed(line)
		}
		t.Fatalf("packaged editorial browser workload exceeded 45 seconds; browser shutdown confirmed: %t", confirmed)
	}
	lines := bytes.Split(bytes.TrimSpace(output.bytes()), []byte("\n"))
	shutdownConfirmed := len(lines) >= 2 && editorialShutdownConfirmed(lines[len(lines)-2])
	if err != nil || stderr.len() != 0 || output.len() > 64<<10 {
		for _, line := range bytes.Split(bytes.TrimSpace(output.bytes()), []byte("\n")) {
			if phase, checkpoint, ok := editorialFailureLabel(line); ok {
				t.Logf("editorial safe failure phase=%s checkpoint=%s", phase, checkpoint)
			}
		}
		t.Fatalf("packaged editorial browser failed; browser shutdown confirmed: %t; raw output withheld to protect fixture credentials", shutdownConfirmed)
	}
	if len(lines) != 3 || !shutdownConfirmed {
		t.Fatal("missing editorial browser shutdown proof or invalid output record count")
	}
	counters, ok := editorialResultCounters(lines[2])
	if !ok {
		t.Fatal("invalid editorial browser result; raw output withheld")
	}
	daemon.stop(t)
	if external.Load() != 0 {
		t.Fatal("editorial browser smoke attempted external HTTP")
	}
	if binaryHash(t, binary) != hash {
		t.Fatal("editorial browser smoke changed fcd")
	}
	t.Logf("packaged editorial browser passed: elapsed=%s editorial_reads=%d compact_reads=%d individual_reads=%d external_http=0 browser_domain_writes=0 browser_errors=0 session_posts=1 session_deletes=1 fixture_entries=%d appearance_fixture_calls=1 publication_fixture_calls=5 public_reads=2 public_snapshots=1 public_history=0 public_private_requests=0 public_private_session_lookups=0 public_writes=0 public_errors=0 viewports=1440,390,320", time.Since(started).Round(time.Millisecond), counters["editorial_reads"], counters["compact_reads"], counters["individual_reads"], counters["fixture_entries"])
}

func editorialShutdownConfirmed(line []byte) bool {
	var proof struct {
		Event  string `json:"event"`
		Closed bool   `json:"closed"`
	}
	return json.Unmarshal(line, &proof) == nil && proof.Event == "browser_shutdown" && proof.Closed
}

func TestEditorialBrowserShutdownProofDoesNotDependOnPass(t *testing.T) {
	if !editorialShutdownConfirmed([]byte(`{"event":"browser_shutdown","closed":true}`)) {
		t.Fatal("confirmed browser shutdown was not recognized")
	}
	for _, record := range []string{`{"state":"PASS"}`, `{"state":"FAIL"}`, `{"event":"browser_shutdown","closed":false}`} {
		if editorialShutdownConfirmed([]byte(record)) {
			t.Fatal("assertion outcome or failed close became shutdown proof")
		}
	}
}

// Every measured counter must decode as an explicit integer, even when the
// expected count is zero. Unreported activity is not proof of no activity.
func editorialResultCounters(line []byte) (map[string]int, bool) {
	var record map[string]json.RawMessage
	if json.Unmarshal(line, &record) != nil || string(record["state"]) != `"PASS"` {
		return nil, false
	}
	expected := map[string]int{
		"editorial_reads": 2, "compact_reads": 3, "individual_reads": 1, "external_page_requests": 0,
		"fixture_entries": 5, "session_posts": 1, "session_deletes": 1, "session_renewals": 0,
		"domain_writes": 0, "errors": 0, "publication_fixture_calls": 5, "appearance_fixture_calls": 1,
		"public_reads": 2, "public_snapshots": 1, "public_history": 0, "public_private_requests": 0,
		"public_private_session_lookups": 0, "public_writes": 0, "public_errors": 0,
	}
	counters := make(map[string]int, len(expected))
	for key, want := range expected {
		var got *int
		if json.Unmarshal(record[key], &got) != nil || got == nil {
			return nil, false
		}
		switch key {
		case "editorial_reads", "session_renewals":
			if *got < want {
				return nil, false
			}
		default:
			if *got != want {
				return nil, false
			}
		}
		counters[key] = *got
	}
	return counters, true
}

func TestEditorialResultCounters(t *testing.T) {
	const pass = `{"state":"PASS","editorial_reads":2,"compact_reads":3,"individual_reads":1,"external_page_requests":0,"fixture_entries":5,"session_posts":1,"session_deletes":1,"session_renewals":0,"domain_writes":0,"errors":0,"publication_fixture_calls":5,"appearance_fixture_calls":1,"public_reads":2,"public_snapshots":1,"public_history":0,"public_private_requests":0,"public_private_session_lookups":0,"public_writes":0,"public_errors":0}`
	if _, ok := editorialResultCounters([]byte(pass)); !ok {
		t.Fatal("explicit zero counters rejected")
	}
	var record map[string]json.RawMessage
	if err := json.Unmarshal([]byte(pass), &record); err != nil {
		t.Fatal("invalid synthetic counter fixture")
	}
	for key, value := range record {
		if key == "state" {
			continue
		}
		for _, invalid := range []json.RawMessage{nil, []byte("null"), []byte(`"0"`)} {
			if invalid == nil {
				delete(record, key)
			} else {
				record[key] = invalid
			}
			raw, _ := json.Marshal(record)
			if _, ok := editorialResultCounters(raw); ok {
				t.Fatalf("invalid %s counter accepted", key)
			}
		}
		record[key] = value
	}
	for _, key := range []string{"domain_writes", "public_private_session_lookups"} {
		record[key] = json.RawMessage("1")
		raw, _ := json.Marshal(record)
		if _, ok := editorialResultCounters(raw); ok {
			t.Fatalf("unexpected %s activity accepted", key)
		}
		record[key] = json.RawMessage("0")
	}
}

// Only these driver literals may be emitted; no captured line, unknown field,
// dynamic exception text, or stderr reaches the test log.
func editorialFailureLabel(line []byte) (string, string, bool) {
	var failure struct{ State, Phase, Checkpoint string }
	if json.Unmarshal(line, &failure) != nil || failure.State != "FAIL" {
		return "", "", false
	}
	switch failure.Phase {
	case "configuration":
		if failure.Checkpoint == "" {
			return failure.Phase, failure.Checkpoint, true
		}
	case "connect":
		if failure.Checkpoint == "connect-form" {
			return failure.Phase, failure.Checkpoint, true
		}
	case "project-editorial":
		switch failure.Checkpoint {
		case "ordered-content", "section-count", "section-order", "markdown", "no-markdown-images", "private-editorial-content", "read-count", "canvas-markdown",
			"layout-1440", "layout-390", "layout-320", "section-anchor-1440", "section-anchor-390", "section-anchor-320", "live-update", "mounted-editorial-continuation", "mounted-editorial-automatic-restart", "mounted-editorial-cursorless-retry", "closed-catalogue", "mounted-editorial-idle-reinvalidation", "catalogue-detail", "disconnect":
			return failure.Phase, failure.Checkpoint, true
		}
	case "public-editorial":
		switch failure.Checkpoint {
		case "publication-fixture", "public-content", "public-heading", "public-snapshot", "public-order", "public-markdown", "public-links", "public-privacy",
			"public-layout-1440", "public-layout-390", "public-layout-320", "public-request-privacy":
			return failure.Phase, failure.Checkpoint, true
		}
	}
	return "", "", false
}

func TestEditorialFailureLabel(t *testing.T) {
	tests := []struct{ phase, checkpoint string }{
		{"configuration", ""}, {"connect", "connect-form"},
		{"project-editorial", "section-count"}, {"project-editorial", "section-order"},
		{"project-editorial", "markdown"}, {"project-editorial", "no-markdown-images"},
		{"project-editorial", "private-editorial-content"}, {"project-editorial", "read-count"},
		{"project-editorial", "mounted-editorial-continuation"}, {"project-editorial", "mounted-editorial-automatic-restart"},
		{"project-editorial", "mounted-editorial-cursorless-retry"},
		{"public-editorial", "public-request-privacy"},
	}
	for _, tc := range tests {
		raw, _ := json.Marshal(map[string]string{"state": "FAIL", "phase": tc.phase, "checkpoint": tc.checkpoint, "captured": "SYNTHETIC_SECRET"})
		phase, checkpoint, ok := editorialFailureLabel(raw)
		if !ok || phase != tc.phase || checkpoint != tc.checkpoint {
			t.Fatalf("fixed label not preserved for %s/%s", tc.phase, tc.checkpoint)
		}
	}
	for _, raw := range []string{
		"SYNTHETIC_SECRET",
		`{"state":"FAIL","phase":"project-editorial","checkpoint":"section-count SYNTHETIC_SECRET"}`,
		`{"state":"FAIL","phase":"public-editorial","checkpoint":"section-count"}`,
		`{"state":"FAIL","phase":"SYNTHETIC_SECRET","checkpoint":"section-count"}`,
		`{"state":"PASS","phase":"project-editorial","checkpoint":"section-count"}`,
	} {
		if phase, checkpoint, ok := editorialFailureLabel([]byte(raw)); ok || phase != "" || checkpoint != "" {
			t.Fatal("unexpected browser driver label was not withheld")
		}
	}
}

func seedBrowserReadOnlyCredential(t *testing.T, ctx context.Context, data, instance, project, admin, private string) string {
	t.Helper()
	store, err := core.Open(ctx, data)
	if err != nil {
		t.Fatal("read-only browser fixture unavailable")
	}
	defer store.Close()
	if store.InstanceID() != instance {
		t.Fatal("read-only browser fixture identity changed")
	}
	secret := make([]byte, 32)
	if _, err := rand.Read(secret); err != nil {
		t.Fatal("read-only browser credential unavailable")
	}
	token := hex.EncodeToString(secret)
	digest := sha256.Sum256([]byte(token))
	raw, err := json.Marshal(map[string]any{"token_sha256": hex.EncodeToString(digest[:]), "permissions": []string{"read"}})
	if err != nil {
		t.Fatal("read-only browser fixture JSON unavailable")
	}
	request := httptest.NewRequest(http.MethodPost, "/api/v1/projects/"+project+"/credentials", bytes.NewReader(raw)).WithContext(ctx)
	request.Header.Set("Authorization", "Bearer "+admin)
	request.Header.Set("X-FC-Instance", instance)
	request.Header.Set("Idempotency-Key", core.NewID("browser_readonly"))
	response := httptest.NewRecorder()
	server.New(store).ServeHTTP(response, request)
	if response.Code != http.StatusOK {
		t.Fatal("read-only browser credential setup refused")
	}
	filename := filepath.Join(private, "browser-readonly.token")
	if os.WriteFile(filename, []byte(token+"\n"), 0600) != nil {
		t.Fatal("private read-only browser credential unavailable")
	}
	return filename
}
