package offsite

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/FireController-FireDevOps/FireController/internal/backuphealth"
	"golang.org/x/sys/windows"
)

func TestBatchHealthWindowsDeniedCreationUsesFallback(t *testing.T) {
	dir := t.TempDir()
	blocked := filepath.Join(dir, "inspect-only")
	if err := os.Mkdir(blocked, 0700); err != nil {
		t.Fatal(err)
	}
	// Deny FILE_ADD_FILE on just this disposable directory. Its metadata
	// stays readable and the parent remains writable for the fallback.
	if output, err := exec.Command("icacls.exe", blocked, "/deny", "*S-1-1-0:(WD)").CombinedOutput(); err != nil {
		t.Fatalf("setting fixture permissions: %v: %s", err, output)
	}
	if _, err := os.Lstat(blocked); err != nil {
		t.Fatal(err)
	}
	if file, err := os.CreateTemp(blocked, "probe"); err == nil {
		file.Close()
		t.Fatal("fixture allowed file creation")
	} else if !errors.Is(err, os.ErrPermission) {
		t.Fatalf("expected access denied, got %v", err)
	}

	config := filepath.Join(dir, "destination.json")
	b := BatchConfig{Configs: []string{config}, StateDir: filepath.Join(dir, "batch")}
	configs := []Config{{SourceRoot: filepath.Join(dir, "source"), StateDir: filepath.Join(dir, "state"),
		RcloneBinary: filepath.Join(dir, "rclone.exe"), RcloneConfig: filepath.Join(dir, "rclone.conf")}}
	first := batchHealthReport{Config: config, Label: "First", File: filepath.Join(blocked, "report.json")}
	fallback := batchHealthReport{Config: config, Label: "Fallback", File: filepath.Join(dir, "good.json")}
	h := batchHealth{Reports: []batchHealthReport{first, fallback}}
	got := h.forBatch(b, configs)
	if got == nil || len(got.Reports) != 1 || got.Reports[0] != fallback {
		t.Fatalf("expected fallback report, got %+v", got)
	}
}

func TestBatchHealthWindowsLongDirectory(t *testing.T) {
	dir := t.TempDir()
	for len(dir) < 300 {
		dir = filepath.Join(dir, "long-directory")
	}
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := backuphealth.CheckMirrorOutput(filepath.Join(dir, "report.json")); err != nil {
		t.Fatal(err)
	}
}

func TestBatchHealthWindowsDeniedRenameUsesFallback(t *testing.T) {
	// An elevated CI runner can rename despite the inherited deny. Drop
	// privileges only in a disposable child running this one ACL fixture.
	const child = "FC_TEST_ORDINARY_RENAME"
	if os.Getenv(child) != "1" {
		exe, err := os.Executable()
		if err != nil {
			t.Fatal(err)
		}
		cmd := exec.Command(exe, "-test.run=^"+t.Name()+"$", "-test.v")
		cmd.Env = append(os.Environ(), child+"=1")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("ordinary rename check: %v: %s", err, out)
		}
		return
	}
	var token windows.Token
	if err := windows.OpenProcessToken(windows.CurrentProcess(), windows.TOKEN_ADJUST_PRIVILEGES, &token); err != nil {
		t.Fatal(err)
	}
	defer token.Close()
	if err := windows.AdjustTokenPrivileges(token, true, nil, 0, nil, nil); err != nil {
		t.Fatal(err)
	}

	dir := t.TempDir()
	blocked := filepath.Join(dir, "no-rename")
	if err := os.Mkdir(blocked, 0700); err != nil {
		t.Fatal(err)
	}
	acl := func(args ...string) {
		t.Helper()
		out, err := exec.Command("icacls.exe", append([]string{blocked}, args...)...).CombinedOutput()
		if err != nil {
			t.Fatalf("setting fixture permissions: %v: %s", err, out)
		}
	}
	t.Cleanup(func() { acl("/remove:d", "*S-1-1-0", "/T") })
	acl("/deny", "*S-1-1-0:(DC)", "*S-1-1-0:(OI)(IO)(DE)")
	probe := filepath.Join(blocked, "probe")
	if err := os.WriteFile(probe, nil, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(probe, probe+".moved"); !errors.Is(err, os.ErrPermission) {
		t.Fatalf("expected rename denial, got %v", err)
	}

	config := filepath.Join(dir, "destination.json")
	b := BatchConfig{Configs: []string{config}, StateDir: filepath.Join(dir, "batch")}
	c := Config{Version: 1, InstanceID: "instance_0123456789abcdef0123456789abcdef", SourceRoot: filepath.Join(dir, "source"), StateDir: filepath.Join(dir, "state"),
		RcloneBinary: filepath.Join(dir, "rclone.exe"), RcloneConfig: filepath.Join(dir, "rclone.conf"), Remote: "cloud:archive", Keep: 1, Timeout: "1m", MaxBundleBytes: 16 << 20}
	if err := writeJSON(config, c); err != nil {
		t.Fatal(err)
	}
	first := batchHealthReport{Config: config, Label: "First", File: filepath.Join(blocked, "report.json")}
	fallback := batchHealthReport{Config: config, Label: "Fallback", File: filepath.Join(dir, "good.json")}
	h := batchHealth{MaxAgeSeconds: 10800, Reports: []batchHealthReport{first, fallback}, configs: b.Configs}
	h.forBatch(b, []Config{c}).report(t.Context(), 0)
	if got, err := backuphealth.ReadMirror(fallback.File); err != nil || got.Label != fallback.Label {
		t.Fatalf("missing fallback report: %+v %v", got, err)
	}
}
