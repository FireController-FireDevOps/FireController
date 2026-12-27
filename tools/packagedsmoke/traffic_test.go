//go:build packaged_smoke && linux

package packagedsmoke

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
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
	defer cancel()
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
	// Include the archive fixture's newer queue with a mix of open, merged
	// and unknown states. A single PR would mask the cost of a full queue.
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://"+daemon.address+"/api/v1/projects/"+project+"/reviews/observations", bytes.NewReader(observation))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+admin)
	req.Header.Set("X-FC-Instance", daemon.instance)
	req.Header.Set("X-FC-Worker", worker)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Idempotency-Key", "traffic-archive")
	client := http.Client{Timeout: 10 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusCreated {
		t.Fatal("traffic fixture observation", resp.StatusCode)
	}
	config, err := json.Marshal(map[string]string{"origin": "http://" + daemon.address, "instance": daemon.instance, "project": project, "worker": worker, "credential": credential})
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
