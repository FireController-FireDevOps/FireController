//go:build packaged_smoke && linux

package packagedsmoke

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestPackagedJobFilesBrowser opens an agent's picture and page in a real
// browser: the session cookie has to reach <img> and <iframe>, and the page's
// own scripts must not run.
func TestPackagedJobFilesBrowser(t *testing.T) {
	in := packagedBrowserInput(t, "job files", 45*time.Second)
	env := []string{"HOME=" + in.private, "USERPROFILE=" + in.private, "TMPDIR=" + in.private, "PATH="}
	data := filepath.Join(in.private, "data")
	bootstrap := startDaemon(t, in.ctx, in.binary, data, env)
	health(t, in.ctx, bootstrap.address)
	admin, err := os.ReadFile(filepath.Join(data, "bootstrap-admin.token"))
	if err != nil {
		t.Fatal("private bootstrap credential unavailable")
	}
	bootstrap.stop(t)
	project, worker, _, writer := seedAccess(t, in.ctx, data, bootstrap.instance, strings.TrimSpace(string(admin)), in.private)
	daemon := startDaemon(t, in.ctx, in.binary, data, env)
	health(t, in.ctx, daemon.address)
	executable, env := playwrightEnvironment(t, env)
	in.runBrowserDriver(t, "job_files_browser.mjs", env, map[string]string{
		"origin": "http://" + daemon.address, "instance": daemon.instance, "project": project, "worker": worker,
		"credential_file": writer, "executable": executable, "proof": browserProofDirectory(t),
	})
}
