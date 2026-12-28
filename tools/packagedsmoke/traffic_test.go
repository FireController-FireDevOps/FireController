//go:build packaged_smoke && linux

package packagedsmoke

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"net/http/httputil"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Opt-in traffic benchmark. Only a fresh loopback daemon ever gets a writer.
func TestWebsiteTraffic(t *testing.T) {
	binary := os.Getenv("FC_TRAFFIC_FCD")
	if binary == "" {
		t.Skip("set FC_TRAFFIC_FCD to an absolute path to the built daemon")
	}
	if !filepath.IsAbs(binary) {
		t.Fatal("absolute path required")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Minute)
	t.Cleanup(cancel)
	private := privateFixtureDirectory(t)
	data := filepath.Join(private, "data")
	env := []string{"HOME=" + private, "TMPDIR=" + private, "PATH=", "HTTPS_PROXY=http://127.0.0.1:1", "HTTP_PROXY=http://127.0.0.1:1", "NO_PROXY=localhost,127.0.0.1"}
	initial := startDaemon(t, ctx, binary, data, env)
	token, err := os.ReadFile(filepath.Join(data, "bootstrap-admin.token"))
	if err != nil {
		t.Fatal(err)
	}
	initial.stop(t)
	admin := strings.TrimSpace(string(token))
	project, worker, _, credential := seedAccess(t, ctx, data, initial.instance, admin, private)
	_, _, _, observation := seedPackagedReviewArchive(t, ctx, data, project, worker, initial.instance, admin)
	daemon := startDaemon(t, ctx, binary, data, env)
	origin := "http://" + daemon.address
	if prior := os.Getenv("FC_TRAFFIC_PRIOR"); prior != "" {
		if !filepath.IsAbs(prior) {
			t.Fatal("absolute prior daemon path required")
		}
		// Keep one browser origin across the simulated deploy. Only the
		// static website switches. API requests always use the same fixture.
		old := startDaemon(t, ctx, prior, filepath.Join(private, "prior"), env)
		gateway := httptest.NewServer(&httputil.ReverseProxy{
			Rewrite: func(r *httputil.ProxyRequest) {
				r.Out.URL.Scheme, r.Out.URL.Host = "http", daemon.address
				if _, err := r.In.Cookie("traffic_prior"); err == nil && !strings.HasPrefix(r.In.URL.Path, "/api/") {
					r.Out.URL.Host = old.address
					r.Out.Header.Del("Cookie")
				}
			},
		})
		t.Cleanup(gateway.Close)
		origin = gateway.URL
	}
	config, err := json.Marshal(map[string]any{
		"origin": origin, "instance": daemon.instance, "project": project, "worker": worker,
		"credential": credential, "adminFile": filepath.Join(data, "bootstrap-admin.token"), "observation": json.RawMessage(observation),
	})
	if err != nil {
		t.Fatal(err)
	}
	name := filepath.Join(private, "traffic.json")
	if err := os.WriteFile(name, config, 0600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(ctx, "node", "../pageshot/traffic.mjs", "--fixture", name)
	cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
	if err := cmd.Run(); err != nil {
		t.Fatal(err)
	}
}
