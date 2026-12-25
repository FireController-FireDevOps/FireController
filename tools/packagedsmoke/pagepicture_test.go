//go:build packaged_smoke && linux

package packagedsmoke

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"image/png"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/core"
	"github.com/FireController-FireDevOps/FireController/internal/server"
	"golang.org/x/sys/unix"
)

type pictureBrowserInput struct {
	ctx                   context.Context
	binary, private, node string
}

func packagedBrowserInput(t *testing.T, label string, budget time.Duration) pictureBrowserInput {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), budget)
	t.Cleanup(cancel)
	private := privateFixtureDirectory(t)
	if os.Chmod(private, 0700) != nil {
		t.Fatal("private browser fixture unavailable")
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
	t.Logf("%s packaged fcd sha256=%x", label, hash)
	t.Cleanup(func() {
		if binaryHash(t, binary) != hash {
			t.Error("browser smoke modified fcd")
		}
	})
	node, err := exec.LookPath("node")
	if err != nil {
		t.Fatal("Node unavailable")
	}
	node, err = filepath.Abs(node)
	if err != nil {
		t.Fatal("invalid Node executable")
	}
	return pictureBrowserInput{ctx, binary, private, node}
}
func startDaemonWithPhase(t *testing.T, ctx context.Context, binary, data string, env []string, phase string, args ...string) *daemonProcess {
	t.Helper()
	t.Log(phase)
	return startDaemon(t, ctx, binary, data, env, args...)
}
func playwrightEnvironment(t *testing.T, env []string) (string, []string) {
	t.Helper()
	executable := os.Getenv("FC_BROWSER_EXECUTABLE")
	if executable != "" {
		if !filepath.IsAbs(executable) {
			t.Fatal("browser executable must be absolute")
		}
		if info, err := os.Stat(executable); err != nil || !info.Mode().IsRegular() {
			t.Fatal("browser executable unavailable")
		}
	}
	browserPath := playwrightBrowserRoot(t)
	if !filepath.IsAbs(browserPath) {
		t.Fatal("Playwright browser cache must be absolute")
	}
	return executable, append(env, "PLAYWRIGHT_BROWSERS_PATH="+browserPath)
}
func playwrightBrowserRoot(t *testing.T) string {
	t.Helper()
	if set := os.Getenv("PLAYWRIGHT_BROWSERS_PATH"); set != "" {
		if !filepath.IsAbs(set) {
			t.Fatal("Playwright browser cache must be absolute")
		}
		return set
	}
	cache, err := os.UserCacheDir()
	if err != nil {
		t.Fatal("Playwright cache unavailable")
	}
	return filepath.Join(cache, "ms-playwright")
}

// The stuck-browser wrapper must use the same default headless shell as the
// pinned Playwright driver, never a newer or older revision left in the cache.
func pictureHeadlessShell(root, webapp string) (string, error) {
	var lock struct {
		Packages map[string]struct{ Version string } `json:"packages"`
	}
	var installed struct{ Version string }
	var manifest struct {
		Browsers []struct {
			Name, Revision    string
			RevisionOverrides map[string]string
		}
	}
	core := filepath.Join(webapp, "node_modules", "playwright-core")
	for _, input := range []struct {
		path  string
		value any
	}{
		{filepath.Join(webapp, "package-lock.json"), &lock},
		{filepath.Join(core, "package.json"), &installed},
		{filepath.Join(core, "browsers.json"), &manifest},
	} {
		raw, err := os.ReadFile(input.path)
		if err != nil {
			return "", err
		}
		if err := json.Unmarshal(raw, input.value); err != nil {
			return "", err
		}
	}
	if installed.Version == "" || lock.Packages["node_modules/playwright-core"].Version != installed.Version {
		return "", fmt.Errorf("installed Playwright differs from package lock")
	}
	var revision string
	for _, browser := range manifest.Browsers {
		if browser.Name != "chromium-headless-shell" {
			continue
		}
		// The pinned Linux headless-shell manifest has no platform-specific
		// revisions. A future change must explicitly account for that mapping.
		number, err := strconv.Atoi(browser.Revision)
		if revision != "" || err != nil || number <= 0 || strconv.Itoa(number) != browser.Revision || len(browser.RevisionOverrides) != 0 {
			return "", fmt.Errorf("unsupported Playwright headless-shell revision")
		}
		revision = browser.Revision
	}
	if revision == "" {
		return "", fmt.Errorf("Playwright headless-shell revision not found")
	}
	var platform string
	switch runtime.GOARCH {
	case "amd64":
		platform = "linux64"
	case "arm64":
		platform = "linux-arm64"
	default:
		return "", fmt.Errorf("unsupported Playwright headless-shell architecture")
	}
	executable := filepath.Join(root, "chromium_headless_shell-"+revision, "chrome-headless-shell-"+platform, "chrome-headless-shell")
	if info, err := os.Stat(executable); err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0111 == 0 {
		return "", fmt.Errorf("pinned Playwright headless-shell executable unavailable: %s", executable)
	}
	return executable, nil
}

func pictureRequest(ctx context.Context, method, url string, body io.Reader) (*http.Response, error) {
	request, err := http.NewRequestWithContext(ctx, method, url, body)
	if err != nil {
		return nil, err
	}
	if method == http.MethodPost {
		request.Header.Set("Content-Type", "application/json")
	}
	return http.DefaultClient.Do(request)
}

func awaitPictureOpen(ctx context.Context, opened, completed <-chan struct{}) error {
	select {
	case <-opened:
		return nil
	case <-completed:
		return fmt.Errorf("picture completed before opening the stuck page")
	case <-ctx.Done():
		return ctx.Err()
	}
}
func freeLoopbackPort(t *testing.T) string {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	_, port, _ := net.SplitHostPort(listener.Addr().String())
	return port
}

// seedConnector gives a new connector key read access to one project as one worker.
func seedConnector(t *testing.T, ctx context.Context, data, instance, project, worker, admin string) string {
	t.Helper()
	store, err := core.Open(ctx, data)
	if err != nil {
		t.Fatal("connector fixture unavailable")
	}
	defer store.Close()
	token := core.NewID("synthetic")
	digest := sha256.Sum256([]byte(token))
	raw, _ := json.Marshal(map[string]any{"token_sha256": hex.EncodeToString(digest[:]), "connector_worker_id": worker, "permissions": []string{"read"}})
	request := httptest.NewRequest(http.MethodPost, "/api/v1/projects/"+project+"/credentials", bytes.NewReader(raw)).WithContext(ctx)
	request.Header.Set("Authorization", "Bearer "+admin)
	request.Header.Set("X-FC-Instance", instance)
	request.Header.Set("Idempotency-Key", core.NewID("connector"))
	response := httptest.NewRecorder()
	server.New(store).ServeHTTP(response, request)
	if response.Code != http.StatusOK {
		t.Fatal("connector setup refused")
	}
	return token
}

// startPictureService runs the real browser service for one site.
func startPictureService(t *testing.T, ctx context.Context, node, origin string, env []string, extra ...string) (string, int) {
	t.Helper()
	service := startPictureServiceProcess(t, ctx, node, origin, env, extra...)
	return service.base, service.pid
}

type pictureServiceProcess struct {
	base   string
	pid    int
	exited <-chan error
}

func startPictureServiceProcess(t *testing.T, ctx context.Context, node, origin string, env []string, extra ...string) pictureServiceProcess {
	t.Helper()
	port := freeLoopbackPort(t)
	executable, env := playwrightEnvironment(t, env)
	if executable != "" {
		env = append(env, "FC_BROWSER_EXECUTABLE="+executable)
	}
	script, _ := filepath.Abs("../pageshot/service.mjs")
	serviceCtx, stopService := context.WithCancel(ctx)
	t.Cleanup(stopService)
	command := exec.CommandContext(serviceCtx, node, script)
	command.Env = append(append(env, "FC_PAGE_PICTURE_ORIGIN="+origin, "FC_PAGE_PICTURE_PORT="+port), extra...)
	command.Stderr, command.WaitDelay = os.Stderr, time.Second
	command.Cancel = func() error { return command.Process.Signal(os.Interrupt) }
	if err := command.Start(); err != nil {
		t.Fatal(err)
	}
	exited := make(chan error, 1)
	go func() {
		exited <- command.Wait()
		close(exited)
	}()
	t.Cleanup(func() { stopService(); <-exited })
	base := "http://127.0.0.1:" + port
	readyCtx, cancelReady := context.WithTimeout(ctx, 5*time.Second)
	defer cancelReady()
	for readyCtx.Err() == nil {
		if response, err := pictureRequest(readyCtx, http.MethodGet, base+"/healthz", nil); err == nil {
			response.Body.Close()
			if response.StatusCode == http.StatusOK {
				return pictureServiceProcess{base: base, pid: command.Process.Pid, exited: exited}
			}
		}
		select {
		case <-readyCtx.Done():
		case <-time.After(50 * time.Millisecond):
		}
	}
	t.Fatal("the page picture service did not start")
	return pictureServiceProcess{}
}

// browserRunning reports whether the service has a browser child process.
func browserRunning(t *testing.T, pid int) bool {
	t.Helper()
	children, err := os.ReadFile(fmt.Sprintf("/proc/%d/task/%d/children", pid, pid))
	if err != nil {
		t.Fatal(err)
	}
	return len(bytes.TrimSpace(children)) != 0
}

// TestPackagedPagePictures takes pictures through the built daemon and the real
// browser with a connector key, the kind hosted agents hold.
func TestPackagedPagePictures(t *testing.T) {
	in := packagedBrowserInput(t, "page-pictures", 50*time.Second)
	ctx, private := in.ctx, in.private
	env := []string{"HOME=" + private, "USERPROFILE=" + private, "TMPDIR=" + private, "PATH="}
	data := filepath.Join(private, "data")
	bootstrap := startDaemonWithPhase(t, ctx, in.binary, data, env, "page-pictures-bootstrap")
	health(t, ctx, bootstrap.address)
	admin, err := os.ReadFile(filepath.Join(data, "bootstrap-admin.token"))
	if err != nil {
		t.Fatal("private bootstrap credential unavailable")
	}
	bootstrap.stop(t)
	adminToken := strings.TrimSpace(string(admin))
	project, worker, _, _ := seedAccess(t, ctx, data, bootstrap.instance, adminToken, private)
	key := seedConnector(t, ctx, data, bootstrap.instance, project, worker, adminToken)

	address := "127.0.0.1:" + freeLoopbackPort(t)
	// As in examples/page-pictures.kubernetes.yaml: a loopback name that leads
	// to the daemon's real address.
	const origin = "http://127.0.0.1"
	pictures, pid := startPictureService(t, ctx, in.node, origin, env, "FC_PAGE_PICTURE_IDLE_MS=1000", "FC_PAGE_PICTURE_CONNECT_TO="+address)
	daemon := startDaemonWithPhase(t, ctx, in.binary, data, env, "page-pictures-restart", "--listen", address, "--page-pictures-enabled", "--page-picture-service", pictures, "--page-picture-origin", origin)
	health(t, ctx, daemon.address)
	call := func(method, path, token, body string) (int, []byte) {
		t.Helper()
		request, _ := http.NewRequestWithContext(ctx, method, "http://"+address+"/api/v1/projects/"+path, strings.NewReader(body))
		request.Header.Set("Authorization", "Bearer "+token)
		request.Header.Set("X-FC-Instance", daemon.instance)
		if token == key {
			request.Header.Set("X-FC-Worker", worker)
		}
		if body != "" {
			request.Header.Set("Idempotency-Key", "page-pictures-setting")
			request.Header.Set("Content-Type", "application/json")
		}
		response, err := http.DefaultClient.Do(request)
		if err != nil {
			t.Fatal(err)
		}
		defer response.Body.Close()
		data, err := io.ReadAll(response.Body)
		if err != nil {
			t.Fatal(err)
		}
		return response.StatusCode, data
	}
	picture := project + "/page-picture?page="

	if browserRunning(t, pid) {
		t.Fatal("the browser started before anyone asked for a picture")
	}
	for _, tc := range []struct {
		query, words  string
		width, height int
	}{
		{"delivery&size=desktop", "packaged smoke", 1440, 900},
		{"reviews&size=phone", "review", 780, 1688},
		{"worker&id=" + worker + "&size=desktop", "worker", 1440, 900},
	} {
		started := time.Now()
		status, data := call("GET", picture+tc.query, key, "")
		var got struct {
			State, Text, Image string
			Failed             []string `json:"failed_requests"`
		}
		if status != 200 || json.Unmarshal(data, &got) != nil {
			t.Fatalf("%s: %d %.300s", tc.query, status, data)
		}
		image, _ := base64.StdEncoding.DecodeString(got.Image)
		size, err := png.DecodeConfig(bytes.NewReader(image))
		if err != nil || size.Width != tc.width || size.Height != tc.height || got.State != "ready" || len(got.Failed) != 0 || !strings.Contains(strings.ToLower(got.Text), tc.words) {
			t.Fatalf("%s: %dx%d state=%s failed=%v text=%.200q (%v)", tc.query, size.Width, size.Height, got.State, got.Failed, got.Text, err)
		}
		t.Logf("%s took %s, %d bytes", tc.query, time.Since(started).Round(time.Millisecond), len(image))
	}
	for deadline := time.Now().Add(8 * time.Second); browserRunning(t, pid); time.Sleep(100 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the browser stayed up after the line emptied")
		}
	}
}

// The synthetic pages are HTML fragments, not complete documents. In
// particular Go's HTTP MIME sniff does not recognize a leading <nav tag.
func writePictureFixtureHTML(w http.ResponseWriter, markup string) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = io.WriteString(w, markup)
}

func TestPictureFixtureServesHTML(t *testing.T) {
	const body = `<nav class="navigation">Words</nav>`
	recorder := httptest.NewRecorder()
	writePictureFixtureHTML(recorder, body)
	response := recorder.Result()
	defer response.Body.Close()
	if got := response.Header.Get("Content-Type"); got != "text/html; charset=utf-8" {
		t.Fatalf("synthetic browser page MIME: %q", got)
	}
	if got := recorder.Body.String(); got != body {
		t.Fatalf("synthetic browser page changed: %q", got)
	}
}

// TestPagePictureServiceIsolation uses a synthetic site: a stuck page fails
// alone, and a page cannot reach any other address.
func TestPagePictureServiceIsolation(t *testing.T) {
	in := packagedBrowserInput(t, "page-picture-isolation", 50*time.Second)
	var reached atomic.Int32
	elsewhere := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { reached.Add(1) }))
	defer elsewhere.Close()
	var cookies atomic.Value
	release := make(chan struct{})
	site := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/projects/p/jobs" {
			select {
			case <-release:
			case <-r.Context().Done():
			}
			return
		}
		cookies.Store(r.Header.Get("Cookie"))
		writePictureFixtureHTML(w, fmt.Sprintf(`<nav class="navigation">Words</nav><img src="%s/image"><script>fetch("%s/fetch",{mode:"no-cors"}).catch(()=>{});localStorage.x=(localStorage.x||"")+"seen";document.body.append(localStorage.x)</script>`, elsewhere.URL, elsewhere.URL))
	}))
	defer site.Close()
	defer close(release)
	env := []string{"HOME=" + in.private, "TMPDIR=" + in.private, "PATH="}
	service, _ := startPictureService(t, in.ctx, in.node, site.URL, env, "FC_PAGE_PICTURE_LIMIT_MS=6000")
	ask := func(origin, path, id string) (int, string) {
		t.Helper()
		body, _ := json.Marshal(map[string]string{"origin": origin, "path": path, "size": "desktop", "cookie_name": "fc-local-browser-" + strings.Repeat(id, 32), "cookie_value": "value" + id, "project_id": "p", "instance_id": "instance", "session_id": strings.Repeat(id, 32), "expires_at": time.Now().Add(time.Minute).UTC().Format(time.RFC3339), "worker_id": ""})
		response, err := pictureRequest(in.ctx, http.MethodPost, service+"/capture", bytes.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		defer response.Body.Close()
		data, _ := io.ReadAll(response.Body)
		var got struct{ Text string }
		_ = json.Unmarshal(data, &got)
		return response.StatusCode, got.Text
	}
	for _, id := range []string{"a", "b"} {
		status, text := ask(site.URL, "/projects/p", id)
		// Require the positive marker on each capture; its absence could
		// otherwise make the isolation test pass without exercising storage.
		if status != 200 || strings.Join(strings.Fields(text), " ") != "Words seen" || strings.Contains(text, "seenseen") {
			t.Fatalf("picture %s: %d %q", id, status, text)
		}
		if got := cookies.Load(); got != "fc-local-browser-"+strings.Repeat(id, 32)+"=value"+id {
			t.Fatal("a picture carried another picture's sign-in")
		}
	}
	if status, _ := ask(site.URL, "/projects/p/jobs", "c"); status != 502 {
		t.Fatalf("stuck page: %d", status)
	}
	if status, _ := ask(site.URL, "/projects/p", "d"); status != 200 {
		t.Fatalf("the picture after a stuck page: %d", status)
	}
	for _, refused := range [][2]string{{elsewhere.URL, "/projects/p"}, {site.URL, "/api/v1/instance"}, {site.URL, "/projects/../x"}, {site.URL, "//example.invalid"}} {
		if status, _ := ask(refused[0], refused[1], "e"); status != 400 {
			t.Fatalf("%v was not refused: %d", refused, status)
		}
	}
	if reached.Load() != 0 {
		t.Fatal("a page reached another address")
	}
}

func pictureBrowserWrapperScript(marker, executable string) string {
	return fmt.Sprintf("#!/bin/sh\nif [ ! -e %s ]; then : > %s; exec /bin/sleep 60; fi\nexec %s \"$@\"\n",
		runSelectionShellQuote(marker), runSelectionShellQuote(marker), runSelectionShellQuote(executable))
}

func TestPictureBrowserWrapperQuotesPaths(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "O'Neil files")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	wrapper, marker, executable := filepath.Join(dir, "browser'wrapper"), filepath.Join(dir, "started'once"), filepath.Join(dir, "fake'browser")
	if err := os.WriteFile(executable, []byte("#!/bin/sh\nprintf '%s\\n' \"$@\"\n"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(wrapper, []byte(pictureBrowserWrapperScript(marker, executable)), 0700); err != nil {
		t.Fatal(err)
	}
	// First start must create the intended marker and enter the controlled sleep;
	// the context kills that process without waiting for a real browser.
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	if output, err := exec.CommandContext(ctx, wrapper).CombinedOutput(); ctx.Err() != context.DeadlineExceeded {
		t.Fatalf("first wrapper did not hang: %v %q", err, output)
	}
	if _, err := os.Stat(marker); err != nil {
		t.Fatal("first wrapper did not create the exact marker", err)
	}
	// A later invocation executes the inert fake binary, preserving arguments.
	ctx, cancel = context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	output, err := exec.CommandContext(ctx, wrapper, "two words", "O'Neil").CombinedOutput()
	if err != nil || string(output) != "two words\nO'Neil\n" {
		t.Fatalf("recovery wrapper output %q: %v", output, err)
	}
}

// disposeStoppedPictureBrowser simulates retiring the isolated browser service's
// processes when its container is replaced. The pidfd pins the original child;
// never issue a group signal unless the exact original leader still exists and
// owns that detached group.
func waitPictureBrowserGroupAbsent(pid int) error {
	deadline := time.Now().Add(5 * time.Second)
	for {
		// Signal zero only probes group existence. An ambiguous or lingering
		// group, including unreaped tasks, must never authorize replacement.
		err := unix.Kill(-pid, 0)
		if errors.Is(err, unix.ESRCH) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("cannot verify original browser group absence: %w", err)
		}
		if !time.Now().Before(deadline) {
			return fmt.Errorf("original browser group remained after fixture retirement")
		}
		time.Sleep(25 * time.Millisecond)
	}
}

// Check the kernel's exact process-group signal capability before stopping any
// fixture browser. Signal zero does not stop or kill the group. There is no
// safe numeric-PGID fallback if the original leader can exit and be reused.
func probePictureBrowserGroupSignal(pidfd int, send func(int, unix.Signal, *unix.Siginfo, int) error) error {
	if err := send(pidfd, 0, nil, unix.PIDFD_SIGNAL_PROCESS_GROUP); err != nil {
		if errors.Is(err, unix.EINVAL) {
			return fmt.Errorf("browser retirement smoke requires Linux 6.9+ PIDFD_SIGNAL_PROCESS_GROUP support (or a backport): %w", err)
		}
		return fmt.Errorf("cannot verify original browser process-group signal support: %w", err)
	}
	return nil
}

func disposeStoppedPictureBrowser(pid, pidfd int) error {
	fds := []unix.PollFd{{Fd: int32(pidfd), Events: unix.POLLIN}}
	if n, err := unix.Poll(fds, 0); err != nil {
		return err
	} else if n == 1 && fds[0].Revents&unix.POLLIN != 0 {
		// The leader has already exited. Do not signal a numeric group ID
		// that might have been reused. Require that no group remains.
		return waitPictureBrowserGroupAbsent(pid)
	}
	if err := unix.PidfdSendSignal(pidfd, 0, nil, 0); err != nil {
		return fmt.Errorf("cannot confirm original browser group: %w", err)
	}
	if group, err := unix.Getpgid(pid); err != nil || group != pid {
		return fmt.Errorf("original browser no longer owns its isolated process group")
	}
	// Target the original detached group through its pidfd rather than
	// signalling a potentially reused numeric group ID.
	if err := unix.PidfdSendSignal(pidfd, unix.SIGKILL, nil, unix.PIDFD_SIGNAL_PROCESS_GROUP); err != nil && !errors.Is(err, unix.ESRCH) {
		return err
	}
	fds[0].Revents = 0
	if n, err := unix.Poll(fds, 5000); err != nil || n != 1 || fds[0].Revents&unix.POLLIN == 0 {
		return fmt.Errorf("original browser did not exit after fixture retirement: %v", err)
	}
	return waitPictureBrowserGroupAbsent(pid)
}

// TestPagePictureServiceRecoversFromAStuckBrowser: a failed start can recover in
// place, but an unconfirmed retirement holds the browser slot until the
// isolated service exits and its original processes are retired.
func TestPagePictureServiceRecoversFromAStuckBrowser(t *testing.T) {
	in := packagedBrowserInput(t, "page-picture-stuck", 55*time.Second)
	hang := make(chan struct{})
	opened := make(chan struct{}, 1)
	site := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/projects/p/jobs" {
			select {
			case opened <- struct{}{}:
			case <-r.Context().Done():
				return
			}
			select {
			case <-hang:
			case <-r.Context().Done():
			}
			return
		}
		writePictureFixtureHTML(w, `<nav class="navigation">Words</nav>`)
	}))
	defer site.Close()
	defer close(hang)
	env := []string{"HOME=" + in.private, "TMPDIR=" + in.private, "PATH="}
	executable, _ := playwrightEnvironment(t, env)
	if executable == "" {
		var err error
		executable, err = pictureHeadlessShell(playwrightBrowserRoot(t), "../../webapp")
		if err != nil {
			t.Fatal(err)
		}
	}
	// The first start hangs, later ones are the real browser.
	wrapper, marker := filepath.Join(in.private, "browser"), filepath.Join(in.private, "started")
	script := pictureBrowserWrapperScript(marker, executable)
	if err := os.WriteFile(wrapper, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	const limit = 8 * time.Second
	process := startPictureServiceProcess(t, in.ctx, in.node, site.URL, env, "FC_PAGE_PICTURE_LIMIT_MS=8000", "FC_BROWSER_EXECUTABLE="+wrapper)
	service := process.base
	ask := func(path string, status int, within time.Duration) {
		t.Helper()
		started := time.Now()
		body, _ := json.Marshal(map[string]string{"origin": site.URL, "path": path, "size": "desktop", "cookie_name": "fc-local-browser-" + strings.Repeat("a", 32), "cookie_value": "value", "project_id": "p", "instance_id": "instance", "session_id": strings.Repeat("a", 32), "expires_at": time.Now().Add(time.Minute).UTC().Format(time.RFC3339), "worker_id": ""})
		response, err := pictureRequest(in.ctx, http.MethodPost, service+"/capture", bytes.NewReader(body))
		if err != nil {
			t.Error(err)
			return
		}
		defer response.Body.Close()
		if took := time.Since(started); response.StatusCode != status || took > within {
			t.Errorf("%s: %d after %s, want %d within %s", path, response.StatusCode, took, status, within)
		}
	}
	// A start may use half the picture's time.
	ask("/projects/p", 502, limit/2+2*time.Second)
	ask("/projects/p", 200, limit)

	// Probe all exact current fixture children before inducing the stuck page
	// or stopping any browser. An unsupported kernel cannot strand a stopped group.
	childrenPath := fmt.Sprintf("/proc/%d/task/%d/children", process.pid, process.pid)
	children, err := os.ReadFile(childrenPath)
	if err != nil || len(strings.Fields(string(children))) == 0 {
		t.Fatal("no browser to stop", err)
	}
	type stoppedBrowser struct {
		pid, pidfd int
		disposed   bool
	}
	var browsers []*stoppedBrowser
	for _, child := range strings.Fields(string(children)) {
		id, err := strconv.Atoi(child)
		if err != nil || id <= 1 {
			t.Fatal("invalid fixture browser PID")
		}
		pidfd, err := unix.PidfdOpen(id, 0)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = unix.Close(pidfd) })
		current, err := os.ReadFile(childrenPath)
		group, groupErr := unix.Getpgid(id)
		if err != nil || !slices.Contains(strings.Fields(string(current)), child) || groupErr != nil || group != id {
			t.Fatal("browser is no longer the service's isolated child", err, groupErr)
		}
		if err := probePictureBrowserGroupSignal(pidfd, unix.PidfdSendSignal); err != nil {
			t.Fatal(err)
		}
		browsers = append(browsers, &stoppedBrowser{pid: id, pidfd: pidfd})
	}

	failed := make(chan struct{})
	go func() { defer close(failed); ask("/projects/p/jobs", 502, limit+2*time.Second) }()
	if err := awaitPictureOpen(in.ctx, opened, failed); err != nil {
		t.Fatal(err)
	}
	// A changed child census cannot inherit the previous group's capability proof.
	current, err := os.ReadFile(childrenPath)
	if err != nil || len(strings.Fields(string(current))) != len(browsers) {
		t.Fatal("fixture browser children changed before stopping", err)
	}
	for _, browser := range browsers {
		group, groupErr := unix.Getpgid(browser.pid)
		if !slices.Contains(strings.Fields(string(current)), strconv.Itoa(browser.pid)) || groupErr != nil || group != browser.pid {
			t.Fatal("browser is no longer the service's isolated child", groupErr)
		}
		if err := unix.PidfdSendSignal(browser.pidfd, unix.SIGSTOP, nil, 0); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if !browser.disposed {
				if err := disposeStoppedPictureBrowser(browser.pid, browser.pidfd); err != nil {
					t.Error(err)
				}
			}
		})
	}
	select {
	case <-failed:
	case <-in.ctx.Done():
		t.Fatal("stuck picture did not finish before test deadline")
	}
	// A capture queued behind an unresolved close must refuse, not launch a
	// second browser. The original service then exits through its watchdog.
	ask("/projects/p", 502, limit+6*time.Second)
	select {
	case err := <-process.exited:
		var exit *exec.ExitError
		if !errors.As(err, &exit) || exit.ExitCode() != 1 {
			t.Fatal("retirement watchdog did not terminate the service", err)
		}
	case <-in.ctx.Done():
		t.Fatal("retirement watchdog did not terminate the service within the test budget")
	}
	for _, browser := range browsers {
		if err := disposeStoppedPictureBrowser(browser.pid, browser.pidfd); err != nil {
			t.Fatal(err)
		}
		browser.disposed = true
	}
	// A fresh isolated service can take pictures after original child custody
	// ends, as when Kubernetes replaces the exited browser-service container.
	service, _ = startPictureService(t, in.ctx, in.node, site.URL, env, "FC_PAGE_PICTURE_LIMIT_MS=8000", "FC_BROWSER_EXECUTABLE="+wrapper)
	ask("/projects/p", 200, limit)
}

// Inert harness regressions: no installed browser or daemon is needed.
func TestPictureBrowserGroupSignalPreflight(t *testing.T) {
	for _, tc := range []struct {
		name       string
		result     error
		diagnostic string
	}{
		{"supported", nil, ""},
		{"older kernel", unix.EINVAL, "Linux 6.9+ PIDFD_SIGNAL_PROCESS_GROUP"},
		{"unavailable", unix.EPERM, "cannot verify original browser process-group signal support"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			err := probePictureBrowserGroupSignal(42, func(fd int, signal unix.Signal, info *unix.Siginfo, flags int) error {
				calls++
				if fd != 42 || signal != 0 || info != nil || flags != unix.PIDFD_SIGNAL_PROCESS_GROUP {
					t.Fatal("preflight must probe only the exact original group without sending a signal")
				}
				return tc.result
			})
			if calls != 1 || !errors.Is(err, tc.result) || tc.diagnostic != "" && !strings.Contains(err.Error(), tc.diagnostic) {
				t.Fatalf("unexpected preflight result: calls=%d, error=%v", calls, err)
			}
		})
	}
}

func TestPictureHarnessBoundsMissingOpenAndHTTP(t *testing.T) {
	opened, completed := make(chan struct{}), make(chan struct{})
	close(completed)
	if err := awaitPictureOpen(t.Context(), opened, completed); err == nil {
		t.Fatal("early capture failure not observed")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Millisecond)
	defer cancel()
	if err := awaitPictureOpen(ctx, opened, make(chan struct{})); err == nil {
		t.Fatal("missing browser open accepted")
	}
	srv := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { <-r.Context().Done() }))
	defer srv.Close()
	requestCtx, stop := context.WithTimeout(t.Context(), 30*time.Millisecond)
	defer stop()
	if resp, err := pictureRequest(requestCtx, http.MethodGet, srv.URL, nil); err == nil {
		resp.Body.Close()
		t.Fatal("stalled HTTP request escaped context")
	}
}
func TestPictureHarnessUsesExactPlaywrightRoot(t *testing.T) {
	root := filepath.Join(t.TempDir(), "custom-cache")
	t.Setenv("PLAYWRIGHT_BROWSERS_PATH", root)
	t.Setenv("FC_BROWSER_EXECUTABLE", "")
	webapp := filepath.Join(t.TempDir(), "webapp")
	core := filepath.Join(webapp, "node_modules", "playwright-core")
	if err := os.MkdirAll(core, 0700); err != nil {
		t.Fatal(err)
	}
	for path, data := range map[string]string{
		filepath.Join(webapp, "package-lock.json"): `{"packages":{"node_modules/playwright-core":{"version":"1.65.1"}}}`,
		filepath.Join(core, "package.json"):        `{"version":"1.65.1"}`,
		filepath.Join(core, "browsers.json"):       `{"browsers":[{"name":"chromium-headless-shell","revision":"1255"}]}`,
	} {
		if err := os.WriteFile(path, []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	platform := "linux64"
	if runtime.GOARCH == "arm64" {
		platform = "linux-arm64"
	}
	shell := func(revision string) string {
		return filepath.Join(root, "chromium_headless_shell-"+revision, "chrome-headless-shell-"+platform, "chrome-headless-shell")
	}
	executable := shell("1255")
	for _, file := range []string{shell("1254"), shell("9999"), executable} {
		if err := os.MkdirAll(filepath.Dir(file), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(file, nil, 0700); err != nil {
			t.Fatal(err)
		}
	}
	if got, err := pictureHeadlessShell(playwrightBrowserRoot(t), webapp); err != nil || got != executable {
		t.Fatalf("custom shell %q %v", got, err)
	}
	if err := os.Remove(executable); err != nil {
		t.Fatal(err)
	}
	if got, err := pictureHeadlessShell(playwrightBrowserRoot(t), webapp); err == nil || got != "" {
		t.Fatalf("accepted different cached revision %q %v", got, err)
	}
	if err := os.WriteFile(executable, nil, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(core, "package.json"), []byte(`{"version":"1.65.2"}`), 0600); err != nil {
		t.Fatal(err)
	}
	if got, err := pictureHeadlessShell(playwrightBrowserRoot(t), webapp); err == nil || got != "" {
		t.Fatalf("accepted unpinned Playwright package %q %v", got, err)
	}
	if got := playwrightBrowserRoot(t); got != root {
		t.Fatalf("custom cache root %q", got)
	}
	_, env := playwrightEnvironment(t, nil)
	if env[len(env)-1] != "PLAYWRIGHT_BROWSERS_PATH="+root {
		t.Fatalf("child cache root %v", env)
	}
}

// An oversized streaming body must get its typed refusal without waiting for
// the terminal chunk, and must never enter the capture queue or open Chromium.
func TestPagePictureServiceRejectsOversizedBody(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	node, err := exec.LookPath("node")
	if err != nil {
		t.Fatal(err)
	}
	node, err = filepath.Abs(node)
	if err != nil {
		t.Fatal(err)
	}
	private := privateFixtureDirectory(t)
	base, _ := startPictureService(t, ctx, node, "http://127.0.0.1:1", []string{"HOME=" + private, "TMPDIR=" + private, "PATH="})
	address := strings.TrimPrefix(base, "http://")
	conn, err := net.DialTimeout("tcp", address, 3*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if err := conn.SetDeadline(time.Now().Add(5 * time.Second)); err != nil {
		t.Fatal(err)
	}
	if _, err = fmt.Fprintf(conn, "POST /capture HTTP/1.1\r\nHost: %s\r\nTransfer-Encoding: chunked\r\nConnection: keep-alive\r\n\r\n", address); err != nil {
		t.Fatal(err)
	}
	for _, size := range []int{8192, 8193} {
		if _, err = fmt.Fprintf(conn, "%x\r\n%s\r\n", size, strings.Repeat(" ", size)); err != nil {
			t.Fatal(err)
		}
	}
	// No terminating zero chunk: the service must refuse immediately.
	reader := bufio.NewReader(conn)
	response, err := http.ReadResponse(reader, &http.Request{Method: http.MethodPost})
	if err != nil {
		t.Fatal("oversized request did not receive its typed refusal", err)
	}
	raw, err := io.ReadAll(response.Body)
	response.Body.Close()
	if err != nil || response.StatusCode != 400 || !response.Close || string(raw) != `{"error":"invalid_request"}` {
		t.Fatalf("oversized body response %d close=%v body=%q err=%v", response.StatusCode, response.Close, raw, err)
	}
	if _, err = reader.ReadByte(); err != io.EOF {
		t.Fatalf("oversized connection remained open: %v", err)
	}

	// At the exact bound, a completed malformed body gets the ordinary typed
	// refusal without closing its keep-alive connection.
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, base+"/capture", strings.NewReader(strings.Repeat(" ", 16<<10)))
	if err != nil {
		t.Fatal(err)
	}
	client := &http.Client{Timeout: 3 * time.Second}
	exact, err := client.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	raw, err = io.ReadAll(exact.Body)
	exact.Body.Close()
	if err != nil || exact.StatusCode != 400 || exact.Close || string(raw) != `{"error":"invalid_request"}` {
		t.Fatalf("exact-bound response %d close=%v body=%q err=%v", exact.StatusCode, exact.Close, raw, err)
	}
	healthy, err := client.Get(base + "/healthz")
	if err != nil {
		t.Fatal(err)
	}
	healthy.Body.Close()
	if healthy.StatusCode != 200 {
		t.Fatalf("service unhealthy after rejected body: %d", healthy.StatusCode)
	}
	client.CloseIdleConnections()
}
