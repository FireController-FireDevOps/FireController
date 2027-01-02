//go:build !windows

package clientupdate

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/clientbundle"
	"github.com/FireController-FireDevOps/FireController/internal/clientbundlemodel"
	"github.com/FireController-FireDevOps/FireController/internal/core"
	"github.com/FireController-FireDevOps/FireController/internal/fixturestore"
	"github.com/FireController-FireDevOps/FireController/internal/inbox"
	"github.com/FireController-FireDevOps/FireController/internal/instancehealth"
	"github.com/FireController-FireDevOps/FireController/internal/reviewexec"
	"github.com/FireController-FireDevOps/FireController/internal/reviews"
	"github.com/FireController-FireDevOps/FireController/internal/server"
)

var (
	revisionA = strings.Repeat("a", 40)
	revisionB = strings.Repeat("b", 40)
	revisionC = strings.Repeat("c", 40)
)

func TestMain(m *testing.M) {
	mark := regexp.MustCompile(`# revision ([0-9a-f]{40})`)
	binaryRevision = func(path string) string {
		data, _ := os.ReadFile(path)
		if match := mark.FindSubmatch(data); match != nil {
			return string(match[1])
		}
		return ""
	}
	os.Exit(m.Run())
}

// release is a bundle in the making; tests damage one part of it.
type release struct {
	revision string
	programs map[string]string
	digests  map[string]string // recorded instead of the real ones
	entries  []tar.Header      // extra entries
}

func newRelease(revision string) *release {
	head := "#!/bin/sh\n# revision " + revision + "\n"
	return &release{revision: revision, programs: map[string]string{
		"fc":      head + `case "$*" in version) echo '{"source_revision":"` + revision + `"}';; *doctor) echo '{"verified":true}';; *) exit 2;; esac` + "\n",
		"fcmcp":   head + successfulTrialHandshake("2025-06-18") + "\n",
		"fc-wake": head + `test "$1" = -verify && echo '{"source_revision":"` + revision + `"}'` + "\n",
	}}
}

func digest(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func (r *release) archive(t *testing.T) []byte {
	t.Helper()
	var out bytes.Buffer
	zipped := gzip.NewWriter(&out)
	writer := tar.NewWriter(zipped)
	add := func(header tar.Header, body string) {
		header.Size = int64(len(body))
		if err := writer.WriteHeader(&header); err != nil {
			t.Fatal(err)
		}
		_, _ = writer.Write([]byte(body))
	}
	manifest := releaseManifest{SourceRevision: r.revision, Platform: Platform(), BinarySHA256: map[string]string{}}
	for _, name := range binaries {
		manifest.BinarySHA256[name] = digest([]byte(r.programs[name]))
		add(tar.Header{Name: "bin/" + name, Typeflag: tar.TypeReg, Mode: 0o755}, r.programs[name])
	}
	for name, recorded := range r.digests {
		manifest.BinarySHA256[name] = recorded
	}
	data, _ := json.Marshal(manifest)
	add(tar.Header{Name: "source.json", Typeflag: tar.TypeReg, Mode: 0o644}, string(data))
	for _, header := range r.entries {
		add(header, "")
	}
	if writer.Close() != nil || zipped.Close() != nil {
		t.Fatal("archive")
	}
	return out.Bytes()
}

// fixture is one machine with revisionA installed, wake helper included, that
// follows a real service.
type fixture struct {
	Installation
	t        *testing.T
	store    *core.Store
	service  *httptest.Server
	handler  atomic.Pointer[http.ServeMux]
	requests atomic.Int64
	binding  Binding
}

func setup(t *testing.T) *fixture {
	t.Helper()
	dir := t.TempDir()
	f := &fixture{t: t, Installation: Installation{Root: filepath.Join(dir, "clients"), Home: filepath.Join(dir, "home")}}
	f.store = fixturestore.Open(t, filepath.Join(dir, "data"), "clientupdate", reviews.EnsureSchema, reviewexec.EnsureSchema, inbox.EnsureSchema, instancehealth.EnsureSchema)
	f.service = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.requests.Add(1)
		f.handler.Load().ServeHTTP(w, r)
	}))
	t.Cleanup(f.service.Close)
	f.publish(nil)

	token := filepath.Join(dir, "data", "bootstrap-admin.token")
	admin, err := os.ReadFile(token)
	if err != nil {
		t.Fatal(err)
	}
	create := func(path string, body any) string {
		data, _ := json.Marshal(body)
		r := httptest.NewRequest(http.MethodPost, path, bytes.NewReader(data))
		r.Header.Set("Authorization", "Bearer "+strings.TrimSpace(string(admin)))
		r.Header.Set("Idempotency-Key", core.NewID("test"))
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		f.handler.Load().ServeHTTP(w, r)
		var out struct {
			ID string `json:"id"`
		}
		if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &out) != nil {
			t.Fatal(w.Code, w.Body.String())
		}
		return out.ID
	}
	project := create("/api/v1/projects", map[string]any{"name": "Home", "repository": "example/home"})
	worker := create("/api/v1/projects/"+project+"/workers", map[string]any{"worker_type": "permanent", "name": "Builder"})
	f.binding = Binding{ProfilesFile: filepath.Join(dir, "profiles.json"), Profile: "builder"}
	if err := writeJSON(f.binding.ProfilesFile, map[string]any{"version": 1, "profiles": map[string]any{"builder": map[string]any{
		"server_url": f.service.URL, "instance_id": f.store.InstanceID(), "project_id": project, "worker_id": worker, "credential_file": token,
	}}}); err != nil {
		t.Fatal(err)
	}

	first := newRelease(revisionA)
	if _, err := f.Install(t.Context(), f.local(first), true); err != nil {
		t.Fatal(err)
	}
	if err := writeFile(f.helper(), []byte(first.programs["fc-wake"]), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := f.SetAutoUpdate(&f.binding); err != nil {
		t.Fatal(err)
	}
	return f
}

func (f *fixture) local(r *release) LocalBundle {
	data := r.archive(f.t)
	path := filepath.Join(f.t.TempDir(), "bundle.tar.gz")
	if err := os.WriteFile(path, data, 0o600); err != nil {
		f.t.Fatal(err)
	}
	return LocalBundle{Archive: path, SHA256: digest(data), SourceRevision: r.revision}
}

// publish makes the service offer r, like a deploy. It returns the served file.
func (f *fixture) publish(r *release) string {
	f.t.Helper()
	dir := f.t.TempDir()
	path := filepath.Join(dir, "firecontroller-"+Platform()+".tar.gz")
	if r != nil {
		data := r.archive(f.t)
		if err := os.WriteFile(path, data, 0o600); err != nil {
			f.t.Fatal(err)
		}
		if err := writeJSON(filepath.Join(dir, "manifest.json"), clientbundlemodel.Manifest{SourceRevision: r.revision, Bundles: []clientbundlemodel.Bundle{
			{Platform: Platform(), SHA256: digest(data), Bytes: int64(len(data))},
		}}); err != nil {
			f.t.Fatal(err)
		}
	}
	catalog, err := clientbundle.Load(dir)
	if err != nil {
		f.t.Fatal(err)
	}
	mux := server.New(f.store, server.WithRepositoryResolver(func(_ context.Context, name string) (server.RepositoryIdentity, error) {
		return server.RepositoryIdentity{ID: 1, FullName: name}, nil
	}))
	instancehealth.Register(mux, f.store, nil)
	clientbundle.Register(mux, f.store, catalog, f.t.Context())
	f.handler.Store(mux)
	return path
}

// checkNow runs the automatic check as if the last one was long ago.
func (f *fixture) checkNow() (Result, error) {
	f.t.Helper()
	state := f.readState()
	state.CheckedAt = time.Time{}
	if err := f.writeState(state); err != nil {
		f.t.Fatal(err)
	}
	return f.Check(f.t.Context())
}

func (f *fixture) issues(state string) (count int) {
	f.t.Helper()
	if err := f.store.DB().QueryRow(`SELECT count(*) FROM instance_health_issues WHERE kind='controller_fault' AND state=?`, state).Scan(&count); err != nil {
		f.t.Fatal(err)
	}
	return count
}

func (f *fixture) unchanged(want string) {
	f.t.Helper()
	if f.Current() != want || f.HelperRevision() != want {
		f.t.Fatalf("selected %s, helper %s; want %s", f.Current(), f.HelperRevision(), want)
	}
	if left, _ := filepath.Glob(filepath.Join(f.Root, stagedPrefix+"*")); len(left) != 0 {
		f.t.Fatal("left behind", left)
	}
}

func TestMachineFollowsTheServiceBothWays(t *testing.T) {
	f := setup(t)
	if result, err := f.checkNow(); err != nil || result.State != "none_offered" {
		t.Fatal(result, err)
	}
	for _, step := range []struct{ to, from string }{{revisionB, revisionA}, {revisionA, revisionB}} {
		f.publish(newRelease(step.to))
		result, err := f.checkNow()
		if err != nil || result.State != "updated" || result.PreviousRevision != step.from || result.WakeHelper != "restarting" {
			t.Fatal(result, err)
		}
		f.unchanged(step.to)
		restored, trialID, err := beginFixtureHelper(t.Context(), f.Installation, step.to, fixtureHelperKey)
		if restored || err != nil || trialID == "" || !f.HelperOnTrial() || f.ConfirmHelper(t.Context(), step.to, trialID) != nil || f.HelperOnTrial() {
			t.Fatal("the new helper was not on trial")
		}
	}
	if target, err := os.Readlink(filepath.Join(f.Home, ".local/bin/fctl")); err != nil || target != filepath.Join(f.Root, "current/bin/fc") {
		t.Fatal(target, err)
	}
	// One check covers every program on the machine for a while.
	before := f.requests.Load()
	f.publish(newRelease(revisionC))
	if result, err := f.Check(t.Context()); err != nil || result.State != "unchanged" || f.requests.Load() != before {
		t.Fatal(result, err)
	}
	// And nothing checks while updates are off or another update runs.
	release, held, err := f.lock()
	if err != nil || !held {
		t.Fatal(err)
	}
	if _, err := f.checkNow(); err != nil || f.requests.Load() != before {
		t.Fatal("checked beside a running update", err)
	}
	release()
	if err := f.SetAutoUpdate(nil); err != nil {
		t.Fatal(err)
	}
	if _, err := f.checkNow(); err != nil || f.requests.Load() != before {
		t.Fatal("checked while off", err)
	}
	f.unchanged(revisionA)
}

func TestLocalBundleSelectsRenamedReleaseAndCleansStaging(t *testing.T) {
	f := setup(t)
	f.unchanged(revisionA)

	release := newRelease(revisionB)
	result, err := f.Install(t.Context(), f.local(release), false)
	if err != nil || result.State != "updated" || result.SourceRevision != revisionB || result.PreviousRevision != revisionA || result.WakeHelper != "restarting" {
		t.Fatal(result, err)
	}
	if target, err := os.Readlink(f.current()); err != nil || target != revisionB {
		t.Fatalf("selected release link = %q, err = %v; want %s", target, err, revisionB)
	}
	for _, name := range binaries {
		data, err := os.ReadFile(filepath.Join(f.Root, revisionB, "bin", name))
		if err != nil || !bytes.Equal(data, []byte(release.programs[name])) {
			t.Fatalf("selected release lost exact %s bytes: %v", name, err)
		}
	}
	f.unchanged(revisionB)
}

func TestBadReleaseLeavesTheMachineAsItWas(t *testing.T) {
	broken := "#!/bin/sh\nexit 1\n"
	for name, damage := range map[string]func(*release){
		"other revision":        func(r *release) { r.revision = revisionC },
		"changed program":       func(r *release) { r.digests = map[string]string{"fcmcp": strings.Repeat("0", 64)} },
		"link entry":            func(r *release) { r.entries = []tar.Header{{Name: "docs", Typeflag: tar.TypeSymlink, Linkname: "/"}} },
		"entry outside":         func(r *release) { r.entries = []tar.Header{{Name: "../outside", Typeflag: tar.TypeReg}} },
		"fc does not start":     func(r *release) { r.programs["fc"] = broken },
		"fcmcp does not answer": func(r *release) { r.programs["fcmcp"] = broken },
		"fcmcp null result": func(r *release) {
			r.programs["fcmcp"] = "#!/bin/sh\nread -r request && echo '{\"jsonrpc\":\"2.0\",\"id\":1,\"result\":null}'\n"
		},
		"fcmcp exits after replying": func(r *release) { r.programs["fcmcp"] += "exit 5\n" },
		"fc-wake refuses":            func(r *release) { r.programs["fc-wake"] = broken },
	} {
		t.Run(name, func(t *testing.T) {
			f := setup(t)
			r := newRelease(revisionB)
			damage(r)
			bundle := f.local(r)
			bundle.SourceRevision = revisionB
			if result, err := f.Install(t.Context(), bundle, false); err == nil {
				t.Fatal("accepted", result)
			}
			f.unchanged(revisionA)
			if _, err := os.Stat(filepath.Join(filepath.Dir(f.Root), "outside")); err == nil {
				t.Fatal("wrote outside the installation")
			}
		})
	}
}

func TestDamagedDownloadIsRetriedThenReportedOnce(t *testing.T) {
	f := setup(t)
	served := f.publish(newRelease(revisionB))
	data, err := os.ReadFile(served)
	if err != nil {
		t.Fatal(err)
	}
	data[len(data)/2] ^= 0xff
	if err := os.WriteFile(served, data, 0o600); err != nil {
		t.Fatal(err)
	}
	for attempt := 1; attempt <= maxAttempts; attempt++ {
		if _, err := f.checkNow(); err == nil || !strings.Contains(err.Error(), "SHA-256") {
			t.Fatal(err)
		}
		f.unchanged(revisionA)
		if open := f.issues("open"); open != attempt/maxAttempts {
			t.Fatalf("attempt %d: %d open reports", attempt, open)
		}
	}
	// It now waits for another release instead of downloading again.
	if result, err := f.checkNow(); err != nil || result.State != "unchanged" || f.readState().Failure.Attempts != maxAttempts || f.issues("open") != 1 {
		t.Fatal(result, err)
	}
	f.publish(newRelease(revisionC))
	if result, err := f.checkNow(); err != nil || result.State != "updated" {
		t.Fatal(result, err)
	}
	if f.issues("open") != 0 || f.issues("resolved") != 1 || f.readState().Failure != nil {
		t.Fatal("the report stayed open")
	}
}

func TestUnreachableServiceIsNotAFailedRelease(t *testing.T) {
	f := setup(t)
	r := newRelease(revisionB)
	r.programs["fc"] = strings.Replace(r.programs["fc"], `echo '{"verified":true}'`, "exit 1", 1)
	f.publish(r)
	if _, err := f.checkNow(); err == nil || f.readState().Failure == nil {
		t.Fatal("a refused trial was not counted", err)
	}
	// The service goes away while the trial talks to it.
	ready := f.handler.Load()
	var gone atomic.Bool
	outage := http.NewServeMux()
	outage.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if gone.Load() {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		ready.ServeHTTP(w, r)
		gone.Store(strings.Count(r.URL.Path, "/") == 5) // after the download
	})
	f.handler.Store(outage)
	if _, err := f.checkNow(); err == nil || f.readState().Failure.Attempts != 1 {
		t.Fatalf("an outage was counted: %v %+v", err, f.readState().Failure)
	}
	f.unchanged(revisionA)
}

func TestHelperThatKeepsStoppingGoesBack(t *testing.T) {
	f := setup(t)
	f.publish(newRelease(revisionB))
	if _, err := f.checkNow(); err != nil {
		t.Fatal(err)
	}
	if restored, err := startFixtureHelper(t.Context(), f.Installation, revisionA); restored || err != nil {
		t.Fatal("the running helper was counted", err)
	}
	for start := 1; start <= helperStarts+1; start++ {
		restored, err := startFixtureHelper(t.Context(), f.Installation, revisionB)
		if err != nil || restored != (start > helperStarts) {
			t.Fatal(start, restored, err)
		}
	}
	if f.HelperRevision() != revisionA || f.Current() != revisionB || f.HelperOnTrial() {
		t.Fatal("the previous helper is not back")
	}
	// The next check reports it and does not install it again.
	if _, err := f.checkNow(); err != nil || f.HelperRevision() != revisionA || f.issues("open") != 1 {
		t.Fatal(err, f.HelperRevision(), f.issues("open"))
	}
	f.publish(newRelease(revisionC))
	if _, err := f.checkNow(); err != nil || f.issues("open") != 0 {
		t.Fatal(err)
	}
	f.unchanged(revisionC)
}

func TestOldReleasesStayOnlyWhileUsed(t *testing.T) {
	f := setup(t)
	launcher := filepath.Join(f.Home, ".local/bin/fcmcp-old")
	if err := writeFile(launcher, []byte("exec "+f.Root+"/"+revisionA+"/bin/fcmcp\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	for n := range keepReleases + 2 {
		time.Sleep(5 * time.Millisecond)
		if _, err := f.Install(t.Context(), f.local(newRelease(fmt.Sprintf("%040d", n))), false); err != nil {
			t.Fatal(err)
		}
	}
	for revision, want := range map[string]bool{revisionA: true, fmt.Sprintf("%040d", 0): false, fmt.Sprintf("%040d", 1): false, fmt.Sprintf("%040d", 2): true, fmt.Sprintf("%040d", 4): true} {
		if _, err := os.Stat(filepath.Join(f.Root, revision)); (err == nil) != want {
			t.Fatalf("%s kept=%t", revision, err == nil)
		}
	}
}

func TestPrunePreservesPinnedSymlinkLaunchers(t *testing.T) {
	home := t.TempDir()
	i := Installation{Home: home, Root: filepath.Join(home, ".local/lib/firecontroller")}
	bin := filepath.Join(home, ".local/bin")
	if err := os.MkdirAll(bin, 0755); err != nil {
		t.Fatal(err)
	}
	for n := range keepReleases + 3 {
		dir := filepath.Join(i.Root, fmt.Sprintf("%040d", n))
		target := filepath.Join(dir, "bin/fc")
		if err := writeFile(target, []byte("fixture"), 0755); err != nil {
			t.Fatal(err)
		}
		at := time.Unix(int64(n+1), 0)
		if err := os.Chtimes(dir, at, at); err != nil {
			t.Fatal(err)
		}
		if n < 2 {
			if n == 1 {
				var err error
				target, err = filepath.Rel(bin, target)
				if err != nil {
					t.Fatal(err)
				}
			}
			if err := os.Symlink(target, filepath.Join(bin, fmt.Sprint(n))); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := i.selectRelease(fmt.Sprintf("%040d", keepReleases+2)); err != nil {
		t.Fatal(err)
	}
	removed, err := i.prune(t.Context())
	if err != nil || removed != 1 {
		t.Fatalf("removed %d releases: %v", removed, err)
	}
	for n := range 2 {
		if _, err := os.Stat(filepath.Join(bin, fmt.Sprint(n))); err != nil {
			t.Fatal(err)
		}
	}
}

func TestLocalBundleDefersPruningUntilSelectedReleaseFinishes(t *testing.T) {
	f := setup(t)
	for n := range keepReleases + 1 {
		time.Sleep(5 * time.Millisecond)
		bundle := f.local(newRelease(fmt.Sprintf("%040d", n)))
		bundle.DeferPrune = true
		if _, err := f.Install(t.Context(), bundle, false); err != nil {
			t.Fatal(err)
		}
	}
	oldRelease := filepath.Join(f.Root, revisionA)
	if _, err := os.Stat(oldRelease); err != nil {
		t.Fatal("deferred prune removed the predecessor", err)
	}
	if _, err := f.Prune(t.Context(), revisionA); err == nil {
		t.Fatal("pruned despite a different selected revision")
	}
	if _, err := os.Stat(oldRelease); err != nil {
		t.Fatal("mismatched completion removed the predecessor", err)
	}
	if _, err := f.Prune(t.Context(), f.Current()); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(oldRelease); !os.IsNotExist(err) {
		t.Fatal("normally eligible predecessor was not pruned", err)
	}
}

func TestMachinesWithoutClientsAreLeftAlone(t *testing.T) {
	i := Installation{Root: filepath.Join(t.TempDir(), "clients"), Home: t.TempDir()}
	f := &fixture{t: t, Installation: i}
	if result, err := i.Check(t.Context()); err != nil || result.State != "unchanged" {
		t.Fatal(result, err)
	}
	if _, err := i.Install(t.Context(), f.local(newRelease(revisionB)), false); err != ErrNotInstalled {
		t.Fatal(err)
	}
	if err := i.SetAutoUpdate(&Binding{}); err != ErrNotInstalled {
		t.Fatal(err)
	}
	if _, err := os.Stat(i.Root); !os.IsNotExist(err) {
		t.Fatal("something was installed", err)
	}
}

// The launcher follows current, but a user-owned command has priority.
func TestFctlFollowsCurrentAndPreservesExistingCommand(t *testing.T) {
	dir := t.TempDir()
	i := Installation{Root: filepath.Join(dir, "clients"), Home: filepath.Join(dir, "home")}
	for _, rev := range []string{revisionA, revisionB} {
		target := filepath.Join(i.Root, rev, "bin", "fc")
		if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(target, []byte(rev), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	launcher := filepath.Join(i.Home, ".local", "bin", "fctl")
	for _, rev := range []string{revisionA, revisionB} {
		if err := i.selectRelease(rev); err != nil {
			t.Fatal(err)
		}
		if err := i.linkFctl(); err != nil {
			t.Fatal(err)
		}
		if got, err := os.ReadFile(launcher); err != nil || string(got) != rev {
			t.Fatal(string(got), err)
		}
	}
	if err := os.Remove(launcher); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(launcher, []byte("user command"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := i.linkFctl(); err != nil {
		t.Fatal(err)
	}
	if got, err := os.ReadFile(launcher); err != nil || string(got) != "user command" {
		t.Fatal(string(got), err)
	}
}

func TestClientUpdateDoesNotInstallAnAbsentWakeHelper(t *testing.T) {
	f := setup(t)
	if err := os.Remove(f.helper()); err != nil {
		t.Fatal(err)
	}
	result, err := f.Install(t.Context(), f.local(newRelease(revisionB)), false)
	if err != nil || result.State != "updated" || result.WakeHelper != "" || f.Current() != revisionB {
		t.Fatal(result, err)
	}
	if _, err := os.Stat(f.helper()); !os.IsNotExist(err) {
		t.Fatal("wake helper was installed", err)
	}
}

func TestLocalInstallFailureDistinguishesSelection(t *testing.T) {
	dir := t.TempDir()
	f := &fixture{t: t, Installation: Installation{Root: filepath.Join(dir, "clients"), Home: filepath.Join(dir, "home")}}
	if _, err := f.Install(t.Context(), f.local(newRelease(revisionA)), true); err != nil {
		t.Fatal(err)
	}
	bad := f.local(newRelease(revisionB))
	bad.SHA256 = strings.Repeat("0", 64)
	before, err := f.Install(t.Context(), bad, false)
	if err == nil || before.State != "" || f.Current() != revisionA {
		t.Fatal(before, err, f.Current())
	}
	if err := os.Remove(f.statePath()); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(f.statePath(), 0700); err != nil {
		t.Fatal(err)
	}
	after, err := f.Install(t.Context(), f.local(newRelease(revisionB)), false)
	if err == nil || after.State != "" || f.Current() != revisionA {
		t.Fatal(after, err, f.Current())
	}
}

func TestLocalInstallResolvesOnlyItsFailedRevision(t *testing.T) {
	f := setup(t)
	bad := newRelease(revisionB)
	bad.programs["fc"] = "#!/bin/sh\nexit 1\n"
	f.publish(bad)
	for range maxAttempts {
		if _, err := f.checkNow(); err == nil {
			t.Fatal("invalid automatic offer unexpectedly installed")
		}
	}
	if failure := f.readState().Failure; failure == nil || !failure.Reported || failure.Attempts != maxAttempts || failure.Revision != revisionB || f.issues("open") != 1 {
		t.Fatal("automatic failure not exhausted and reported", failure)
	}
	if result, err := f.Install(t.Context(), f.local(newRelease(revisionB)), false); err != nil || result.State != "updated" {
		t.Fatal(result, err)
	}
	f.unchanged(revisionB)
	if failure := f.readState().Failure; failure == nil || !failure.Reported || failure.Attempts != 0 || failure.Revision != "" || failure.Reason != "" || f.issues("open") != 1 {
		t.Fatal("local success did not preserve the pending resolution", failure)
	}
	if result, err := f.checkNow(); err != nil || result.State != "unchanged" {
		t.Fatal(result, err)
	}
	if f.readState().Failure != nil || f.issues("open") != 0 || f.issues("resolved") != 1 {
		t.Fatal("automatic check did not acknowledge successful local remediation")
	}

	// An unrelated failed offer is not remedied by installing an older revision.
	state := f.readState()
	state.Failure = &Failure{Revision: revisionC, Attempts: maxAttempts, Reason: "still failed"}
	if err := f.writeState(state); err != nil {
		t.Fatal(err)
	}
	if _, err := f.Install(t.Context(), f.local(newRelease(revisionA)), false); err != nil {
		t.Fatal(err)
	}
	if failure := f.readState().Failure; failure == nil || *failure != *state.Failure {
		t.Fatal("unrelated failure was cleared", failure)
	}
	if _, err := f.Install(t.Context(), f.local(newRelease(revisionC)), false); err != nil {
		t.Fatal(err)
	}
	if f.readState().Failure != nil {
		t.Fatal("unreported matching failure was not cleared")
	}
}

func (i Installation) readState() State {
	state, err := i.loadState()
	if err != nil {
		panic(err)
	}
	return state
}

// Existing direct fixture calls use a background context; updater production
// calls use their explicit cancellable context.
func (i Installation) writeState(state State) error {
	return i.writeStateContext(context.Background(), state)
}
func (i Installation) readStateForUpdate() (State, error) {
	return i.readStateForUpdateContext(context.Background())
}
func (i Installation) installHelper(release, revision string, automatic bool) (bool, error) {
	var working State
	return i.installHelperForUpdate(context.Background(), release, revision, automatic, &working)
}
