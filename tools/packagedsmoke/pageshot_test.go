//go:build packaged_smoke && linux

package packagedsmoke

import (
	"bytes"
	"encoding/json"
	"image/png"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestPackagedPageShot runs the real page picture command against the built
// daemon: a read-only key gets private pictures, and any other key is refused.
func TestPackagedPageShot(t *testing.T) {
	in := packagedBrowserInput(t, "page-shot", 45*time.Second)
	ctx, private := in.ctx, in.private
	env := []string{"HOME=" + private, "USERPROFILE=" + private, "TMPDIR=" + private, "PATH="}
	data := filepath.Join(private, "data")
	bootstrap := startDaemonWithPhase(t, ctx, in.binary, data, env, "page-shot-bootstrap")
	health(t, ctx, bootstrap.address)
	admin, err := os.ReadFile(filepath.Join(data, "bootstrap-admin.token"))
	if err != nil {
		t.Fatal("private bootstrap credential unavailable")
	}
	bootstrap.stop(t)
	adminToken := strings.TrimSpace(string(admin))
	project, _, _, writer := seedAccess(t, ctx, data, bootstrap.instance, adminToken, private)
	reader := seedBrowserReadOnlyCredential(t, ctx, data, bootstrap.instance, project, adminToken, private)
	daemon := startDaemonWithPhase(t, ctx, in.binary, data, env, "page-shot-restart")
	health(t, ctx, daemon.address)

	profiles := map[string]any{}
	for name, credential := range map[string]string{"viewer": reader, "writer": writer} {
		profiles[name] = map[string]string{"server_url": "http://" + daemon.address, "instance_id": daemon.instance, "project_id": project, "credential_file": credential}
	}
	raw, _ := json.Marshal(map[string]any{"version": 1, "profiles": profiles})
	profilesFile := filepath.Join(private, "page-shot-profiles.json")
	if os.WriteFile(profilesFile, raw, 0600) != nil {
		t.Fatal("private profiles unavailable")
	}
	checkout := filepath.Join(private, "checkout")
	if os.MkdirAll(filepath.Join(checkout, ".git"), 0700) != nil {
		t.Fatal("checkout fixture unavailable")
	}
	readerToken, _ := os.ReadFile(reader)
	writerToken, _ := os.ReadFile(writer)
	executable, env := playwrightEnvironment(t, env)
	if executable != "" {
		env = append(env, "FC_BROWSER_EXECUTABLE="+executable)
	}
	script, _ := filepath.Abs("../pageshot/pageshot.mjs")

	for _, tc := range []struct {
		name, profile, out, refusal string
		args                        []string
		width, height               int
	}{
		{"desktop", "viewer", "shots", "", []string{"delivery"}, 2880, 1800},
		{"phone", "viewer", "shots", "", []string{"reviews", "--size", "phone"}, 780, 1688},
		{"writable key", "writer", "shots", "This key can make changes", []string{"delivery"}, 0, 0},
		{"inside a checkout", "viewer", "checkout/shots", "must stay out of Git", []string{"delivery"}, 0, 0},
		{"local copy without a key", "missing", "shots", "The page asked for a sign-in", []string{"delivery", "--project", project, "--base-url", "http://" + daemon.address}, 0, 0},
		{"base address elsewhere", "viewer", "shots", "only accepts an address on this computer", []string{"delivery", "--base-url", "https://example.invalid"}, 0, 0},
		{"another site", "viewer", "shots", "Unknown page", []string{"//example.invalid/"}, 0, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			args := append([]string{script, "--profiles-file", profilesFile, "--profile", tc.profile, "--out", filepath.Join(private, tc.out)}, tc.args...)
			command := exec.CommandContext(ctx, in.node, args...)
			var stdout, stderr bytes.Buffer
			command.Env, command.Stdout, command.Stderr, command.WaitDelay = env, &stdout, &stderr, time.Second
			err := command.Run()
			for _, token := range [][]byte{bytes.TrimSpace(readerToken), bytes.TrimSpace(writerToken)} {
				if bytes.Contains(stdout.Bytes(), token) || bytes.Contains(stderr.Bytes(), token) {
					t.Fatal("the command printed its credential")
				}
			}
			if tc.refusal != "" {
				if err == nil || stdout.Len() != 0 || !strings.Contains(stderr.String(), tc.refusal) {
					t.Fatalf("not refused as expected: %v %s", err, stderr.String())
				}
				return
			}
			if err != nil {
				t.Fatalf("page picture failed: %s", stderr.String())
			}
			var result struct {
				Image, Text, State string
				Failed             []string `json:"failed_requests"`
			}
			if json.Unmarshal(stdout.Bytes(), &result) != nil || result.State != "ready" || len(result.Failed) != 0 {
				t.Fatalf("unexpected result: %s", stdout.String())
			}
			for _, file := range []string{result.Image, result.Text} {
				if info, err := os.Stat(file); err != nil || info.Mode().Perm() != 0600 {
					t.Fatal("the picture or its text is missing or not private")
				}
			}
			image, _ := os.ReadFile(result.Image)
			size, err := png.DecodeConfig(bytes.NewReader(image))
			if err != nil || size.Width != tc.width || size.Height != tc.height {
				t.Fatalf("picture is %dx%d, want %dx%d (%v)", size.Width, size.Height, tc.width, tc.height, err)
			}
			if text, _ := os.ReadFile(result.Text); !strings.Contains(strings.ToLower(string(text)), "packaged smoke") {
				t.Fatal("the picture does not show the signed-in project page")
			}
			if proof := browserProofDirectory(t); proof != "" {
				_ = os.WriteFile(filepath.Join(proof, "page-shot-"+tc.name+".png"), image, 0600)
			}
		})
	}
}
