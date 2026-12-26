//go:build packaged_smoke

package packagedsmoke

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/client"
)

// Exercise old calls using already built programs and an actual daemon.
func TestPackagedMapImportSmoke(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	t.Cleanup(cancel)
	private := privateFixtureDirectory(t)
	if err := os.Chmod(private, 0700); err != nil {
		t.Fatal("private map import fixture unavailable")
	}
	binDir := os.Getenv("FC_SMOKE_BIN_DIR")
	if binDir == "" {
		binDir, _ = filepath.Abs("../../bin")
	}
	if !filepath.IsAbs(binDir) {
		t.Fatal("absolute packaged binary directory required")
	}
	suffix := ""
	if runtime.GOOS == "windows" {
		suffix = ".exe"
	}
	fc, fcd := filepath.Join(binDir, "fc"+suffix), filepath.Join(binDir, "fcd"+suffix)
	fcHash, fcdHash := binaryHash(t, fc), binaryHash(t, fcd)
	defer func() {
		if binaryHash(t, fc) != fcHash || binaryHash(t, fcd) != fcdHash {
			t.Error("packaged inputs changed")
		}
	}()
	var providers atomic.Int64
	deny := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { providers.Add(1); w.WriteHeader(502) }))
	t.Cleanup(deny.Close)
	env := []string{"HOME=" + private, "USERPROFILE=" + private, "TMPDIR=" + private, "TMP=" + private, "TEMP=" + private, "PATH=", "HTTP_PROXY=" + deny.URL, "HTTPS_PROXY=" + deny.URL, "NO_PROXY=127.0.0.1,localhost"}
	for _, key := range []string{"SYSTEMROOT", "WINDIR"} {
		if value := os.Getenv(key); value != "" {
			env = append(env, key+"="+value)
		}
	}
	data := filepath.Join(private, "data")
	bootstrap := startDaemon(t, ctx, fcd, data, env)
	adminFile := filepath.Join(data, "bootstrap-admin.token")
	token, err := os.ReadFile(adminFile)
	if err != nil {
		t.Fatal("bootstrap token unavailable")
	}
	bootstrap.stop(t)
	project, worker, _, _ := seedAccess(t, ctx, data, bootstrap.instance, strings.TrimSpace(string(token)), private)
	daemon := startDaemon(t, ctx, fcd, data, env)
	health(t, ctx, daemon.address)
	target, _ := url.Parse("http://" + daemon.address)
	proxy := httputil.NewSingleHostReverseProxy(target)
	var requests atomic.Int64
	gateway := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { requests.Add(1); proxy.ServeHTTP(w, r) }))
	t.Cleanup(func() { gateway.CloseClientConnections(); gateway.Close() })
	profiles := filepath.Join(private, "admin.json")
	call := func(args ...string) json.RawMessage {
		t.Helper()
		body := runCLI(t, ctx, fc, env, append([]string{"--profiles-file", profiles, "--profile", "admin"}, args...)...)
		if bytes.Contains(body, bytes.TrimSpace(token)) {
			t.Fatal("packaged map operation disclosed a credential")
		}
		return body
	}
	call("profile", "create", "--server", gateway.URL, "--instance", daemon.instance, "--project", project, "--worker", worker, "--credential-file", adminFile)
	entry := client.ProjectMapEditable{Kind: "workstream", Title: "Ordinary retained map", Description: "Approved ordinary map content"}
	body, err := json.Marshal(entry)
	if err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(private, "map-entry.json")
	if err = os.WriteFile(file, body, 0600); err != nil {
		t.Fatal(err)
	}
	var created struct {
		ID string `json:"id"`
	}
	decode(t, call("map", "create", "--file", file, "--key", "ordinary-map"), &created)
	if created.ID == "" {
		t.Fatal("ordinary map edit unavailable")
	}
	mapBefore := call("map", "read", created.ID)
	jobsBefore, inboxBefore, publicationBefore := call("jobs", "assigned"), call("inbox", "list"), call("publication", "read")
	beforeRequests := requests.Load()
	for _, args := range [][]string{
		{"history", "collect", "--pulls", "47", "--key", "retired"},
		{"history", "export-page", "missing", "missing", "--output", filepath.Join(private, "never-create")},
		{"import", "state"}, {"import", "preview", "--file", file},
		{"import", "apply", "--file", file, "--preview", strings.Repeat("a", 64), "--key", "retired"},
		{"map", "import-preview", "--file", file},
		{"map", "import-apply", "--file", file, "--preview-sha256", strings.Repeat("a", 64), "--key", "retired"},
		{"map", "import-read", "old"}, {"map", "import-history", "old"}, {"map", "import-revision", "old", "1"},
		{"items", "list"}, {"milestones", "--help"}, {"help", "map", "import-read"},
	} {
		bounded, stop := context.WithTimeout(ctx, stepTimeout)
		command := exec.CommandContext(bounded, fc, append([]string{"--profiles-file", profiles, "--profile", "admin"}, args...)...)
		command.Env = env
		command.WaitDelay = time.Second
		stdout, stderr := &boundedOutput{}, &boundedOutput{}
		command.Stdout, command.Stderr = stdout, stderr
		runErr := command.Run()
		stop()
		if runErr == nil || stdout.len() != 0 || stderr.len() > 4096 || !json.Valid(stderr.bytes()) {
			t.Fatalf("retired CLI did not refuse: %v", args[:2])
		}
		var diagnostic struct {
			Error struct {
				Code string `json:"code"`
			} `json:"error"`
		}
		decode(t, stderr.bytes(), &diagnostic)
		if diagnostic.Error.Code != "feature_removed" || !bytes.Contains(stderr.bytes(), []byte("Do not retry")) || bytes.Contains(stderr.bytes(), bytes.TrimSpace(token)) || bytes.Contains(stderr.bytes(), []byte(file)) {
			t.Fatalf("retired CLI lacked bounded safe refusal: %v", args[:2])
		}
	}
	if requests.Load() != beforeRequests {
		t.Fatal("retired CLI contacted service")
	}
	if _, err = os.Stat(filepath.Join(private, "never-create")); !os.IsNotExist(err) {
		t.Fatal("retired export created output")
	}
	for _, old := range []struct{ method, path string }{
		{"POST", "history/collections"}, {"GET", "history/collections/old/pages"},
		{"GET", "coordination/imports"}, {"POST", "coordination/imports/apply"},
		{"POST", "map/import/preview"}, {"POST", "map/import"}, {"GET", "map/imports/old/history"},
		{"GET", "tracking/items"}, {"POST", "tracking/batch"},
	} {
		req, err := http.NewRequestWithContext(ctx, old.method, gateway.URL+"/api/v1/projects/"+project+"/"+old.path, strings.NewReader("{}"))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer "+strings.TrimSpace(string(token)))
		req.Header.Set("X-FC-Instance", daemon.instance)
		req.Header.Set("X-FC-Worker", worker)
		req.Header.Set("Content-Type", "application/json")
		response, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		raw, readErr := io.ReadAll(io.LimitReader(response.Body, 4097))
		response.Body.Close()
		if readErr != nil || len(raw) > 4096 || response.StatusCode != http.StatusGone || !bytes.Contains(raw, []byte("feature_removed")) || bytes.Contains(raw, bytes.TrimSpace(token)) {
			t.Fatalf("retired HTTP route did not refuse: %s %s status=%d", old.method, old.path, response.StatusCode)
		}
	}
	if !jsonEqual(mapBefore, call("map", "read", created.ID)) || !jsonEqual(jobsBefore, call("jobs", "assigned")) || !jsonEqual(inboxBefore, call("inbox", "list")) || !jsonEqual(publicationBefore, call("publication", "read")) {
		t.Fatal("retired calls changed ordinary retained state")
	}
	if providers.Load() != 0 {
		t.Fatal("retired calls contacted an external provider")
	}
	t.Logf("packaged retirement fc=%x fcd=%x; local CLI refusal, HTTP 410 and ordinary map/job/inbox/publication state passed; HTTP=%d external=%d", fcHash, fcdHash, requests.Load(), providers.Load())
}
