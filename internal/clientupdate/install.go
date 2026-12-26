// Package clientupdate keeps one machine's installed fc, fcmcp and fc-wake
// matched to the service it uses. A new release is downloaded, checked, tried
// out and only then selected; docs/client-updates.md owns the contract.
package clientupdate

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	fileinfo "debug/buildinfo"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strings"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/clientbundlemodel"
)

const (
	// keepReleases are kept beside each other so a machine can go back.
	keepReleases = 3
	// maxInstalledBytes and maxInstalledFiles bound one extracted release.
	maxInstalledBytes = 1 << 30
	maxInstalledFiles = 50_000
	stagedPrefix      = ".staged-"
)

// binaries are what every bundle carries. fc-wake is only put to use where the
// wake helper is installed.
var binaries = []string{"fc", "fcmcp", "fc-wake"}

// Installation is one managed client folder: <root>/<revision> releases, the
// `current` link that selects one, and optionally <root>/wake/fc-wake.
type Installation struct {
	Root string
	// Home holds the launchers and fctl; tests replace it.
	Home string
}

// Locate returns the installation the running executable belongs to, or the
// default folder when it runs from somewhere else.
func Locate() (Installation, bool, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return Installation{}, false, err
	}
	if executable, err := os.Executable(); err == nil {
		if root, ok := managedRoot(executable); ok {
			return Installation{Root: root, Home: home}, true, nil
		}
	}
	return Installation{Root: filepath.Join(home, ".local", "lib", "firecontroller"), Home: home}, false, nil
}

// managedRoot recognizes <root>/<revision>/bin/NAME and <root>/wake/fc-wake.
func managedRoot(executable string) (string, bool) {
	if resolved, err := filepath.EvalSymlinks(executable); err == nil {
		executable = resolved
	}
	parent := filepath.Dir(executable)
	release := filepath.Dir(parent)
	if filepath.Base(parent) == "bin" && clientbundlemodel.ValidRevision(filepath.Base(release)) {
		return filepath.Dir(release), true
	}
	if filepath.Base(parent) == "wake" && filepath.Base(executable) == "fc-wake" {
		return release, true
	}
	return "", false
}

func (i Installation) current() string { return filepath.Join(i.Root, "current") }
func (i Installation) helper() string  { return filepath.Join(i.Root, "wake", "fc-wake") }

// Current is the selected release's revision, or "" when this machine has no
// managed installation.
func (i Installation) Current() string {
	target, err := os.Readlink(i.current())
	if err != nil || !clientbundlemodel.ValidRevision(filepath.Base(target)) {
		return ""
	}
	return filepath.Base(target)
}

// HelperRevision is the installed wake helper's revision, or "" without one.
func (i Installation) HelperRevision() string {
	info, err := os.Stat(i.helper())
	if err != nil || !info.Mode().IsRegular() {
		return ""
	}
	if revision := binaryRevision(i.helper()); revision != "" {
		return revision
	}
	return "unknown"
}

// binaryRevision is replaced by tests, whose programs are scripts.
var binaryRevision = func(path string) string {
	info, err := fileinfo.ReadFile(path)
	if err != nil {
		return ""
	}
	for _, setting := range info.Settings {
		if setting.Key == "vcs.revision" {
			return setting.Value
		}
	}
	return ""
}

type releaseManifest struct {
	SourceRevision string            `json:"source_revision"`
	Platform       string            `json:"platform"`
	BinarySHA256   map[string]string `json:"binary_sha256"`
}

// verifyRelease checks an extracted release against its own manifest and the
// revision and platform this machine asked for.
func verifyRelease(directory, revision string) error {
	data, err := os.ReadFile(filepath.Join(directory, "source.json"))
	if err != nil {
		return errors.New("the bundle has no source manifest")
	}
	var manifest releaseManifest
	if json.Unmarshal(data, &manifest) != nil || manifest.SourceRevision != revision || manifest.Platform != Platform() {
		return errors.New("the bundle is for another revision or platform")
	}
	for _, name := range binaries {
		program := filepath.Join(directory, "bin", name)
		info, err := os.Lstat(program)
		if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0o100 == 0 {
			return fmt.Errorf("the bundled %s is not a regular owner-executable file", name)
		}
		digest, err := fileDigest(program)
		if err != nil || digest != manifest.BinarySHA256[name] {
			return fmt.Errorf("the bundled %s does not match its recorded SHA-256", name)
		}
	}
	return nil
}

// Platform names this machine's bundle.
func Platform() string { return runtime.GOOS + "-" + runtime.GOARCH }

func fileDigest(path string) (string, error) {
	file, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer file.Close()
	digest := sha256.New()
	if _, err := io.Copy(digest, file); err != nil {
		return "", err
	}
	return hex.EncodeToString(digest.Sum(nil)), nil
}

// extract unpacks regular files and folders only, inside directory.
func extract(ctx context.Context, archive io.Reader, directory string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	unzipped, err := gzip.NewReader(localArchiveReader{ctx: ctx, reader: archive})
	if err != nil {
		if cancelled := ctx.Err(); cancelled != nil {
			return cancelled
		}
		return errors.New("the bundle is not a gzip archive")
	}
	defer unzipped.Close()
	reader := tar.NewReader(unzipped)
	var total int64
	for files := 0; ; files++ {
		if err := ctx.Err(); err != nil {
			return err
		}
		header, err := reader.Next()
		if errors.Is(err, io.EOF) {
			return ctx.Err()
		}
		if err != nil {
			return fmt.Errorf("the bundle archive is damaged: %w", err)
		}
		name := filepath.FromSlash(strings.TrimSuffix(header.Name, "/"))
		if !filepath.IsLocal(name) || header.Typeflag != tar.TypeReg && header.Typeflag != tar.TypeDir {
			return errors.New("the bundle holds an unexpected entry")
		}
		if total += header.Size; total > maxInstalledBytes || files > maxInstalledFiles {
			return errors.New("the bundle is larger than a client release can be")
		}
		path := filepath.Join(directory, name)
		if header.Typeflag == tar.TypeDir {
			if err := os.MkdirAll(path, 0o755); err != nil {
				return err
			}
			continue
		}
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			return err
		}
		mode := os.FileMode(0o644)
		if filepath.Dir(name) == "bin" {
			mode = 0o755
		}
		file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, mode)
		if err != nil {
			return err
		}
		// A single compressed entry can expand to almost the entire
		// release limit. Check cancellation between decoded reads too.
		_, err = io.Copy(file, localArchiveReader{ctx: ctx, reader: reader})
		if closeErr := file.Close(); err == nil {
			err = closeErr
		}
		if err != nil {
			return err
		}
	}
}

// selectRelease moves `current` atomically: a launcher sees the old release or
// the new one, never neither. Running programs keep their own open files.
func (i Installation) selectRelease(revision string) error {
	link := filepath.Join(i.Root, ".current.new")
	if err := os.Remove(link); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if err := os.Symlink(revision, link); err != nil {
		return err
	}
	return os.Rename(link, i.current())
}

// linkFctl exposes fc under a name shells with an fc builtin can call.
// Someone else's fctl is left alone.
func (i Installation) linkFctl() error {
	launcher, target := filepath.Join(i.Home, ".local", "bin", "fctl"), filepath.Join(i.current(), "bin", "fc")
	if err := os.MkdirAll(filepath.Dir(launcher), 0o755); err != nil {
		return err
	}
	if err := os.Symlink(target, launcher); err != nil && !errors.Is(err, os.ErrExist) {
		return err
	}
	return nil
}

// prune removes releases beyond the newest few. The selected one and any that
// a local launcher still names always stay.
func (i Installation) prune() (int, error) {
	entries, err := os.ReadDir(i.Root)
	if err != nil {
		return 0, err
	}
	type release struct {
		name string
		at   time.Time
	}
	var releases []release
	for _, entry := range entries {
		if entry.IsDir() && clientbundlemodel.ValidRevision(entry.Name()) {
			if info, err := entry.Info(); err == nil {
				releases = append(releases, release{entry.Name(), info.ModTime()})
			}
		}
	}
	sort.Slice(releases, func(a, b int) bool { return releases[a].at.After(releases[b].at) })
	keep := map[string]bool{i.Current(): true}
	for _, r := range releases {
		if len(keep) < keepReleases {
			keep[r.name] = true
		}
	}
	for name := range i.launcherReferences() {
		keep[name] = true
	}
	removed := 0
	for _, r := range releases {
		if !keep[r.name] {
			if err := os.RemoveAll(filepath.Join(i.Root, r.name)); err != nil {
				return removed, err
			}
			removed++
		}
	}
	return removed, nil
}

func (i Installation) launcherReferences() map[string]bool {
	found := map[string]bool{}
	roots := []string{filepath.Clean(i.Root)}
	if physical, err := filepath.EvalSymlinks(i.Root); err == nil {
		roots = append(roots, physical)
		// Locate may already have resolved the managed root, while a
		// launcher still names the conventional (symlinked) installation.
		conventional := filepath.Join(i.Home, ".local", "lib", "firecontroller")
		if target, err := filepath.EvalSymlinks(conventional); err == nil && target == physical {
			roots = append(roots, conventional)
		}
	}
	var patterns []*regexp.Regexp
	for _, root := range roots {
		patterns = append(patterns, regexp.MustCompile(regexp.QuoteMeta(root)+`/([0-9a-f]{40})/`))
	}
	for _, directory := range []string{filepath.Join(i.Home, ".local", "bin"), filepath.Join(i.Home, ".config", "firecontroller")} {
		// WalkDir does not follow even its starting symlink. Resolve only
		// these declared roots, not arbitrary directories inside them.
		physical, err := filepath.EvalSymlinks(directory)
		if err != nil {
			continue
		}
		_ = filepath.WalkDir(physical, func(path string, entry os.DirEntry, err error) error {
			if err != nil {
				return nil
			}
			var data []byte
			switch {
			case entry.Type()&os.ModeSymlink != 0:
				// A launcher can pin a release directly. Inspect its link
				// without opening a program or walking a linked directory.
				target, err := os.Readlink(path)
				if err != nil {
					return nil
				}
				if !filepath.IsAbs(target) {
					target = filepath.Join(filepath.Dir(path), target)
				}
				data = []byte(filepath.Clean(target) + "/")
				// An intermediate launcher alias may hide the revision in
				// the first link. Resolve its identity without walking into
				// any linked directory; keep the literal reference as well.
				if resolved, err := filepath.EvalSymlinks(path); err == nil {
					data = append(data, []byte("\n"+resolved+"/")...)
				}
			case entry.Type().IsRegular():
				if info, err := entry.Info(); err != nil || info.Size() > 16<<10 {
					return nil
				}
				data, _ = os.ReadFile(path)
			default:
				return nil
			}
			for _, pattern := range patterns {
				for _, match := range pattern.FindAllSubmatch(data, -1) {
					found[string(match[1])] = true
				}
			}
			return nil
		})
	}
	return found
}

// removeStaged clears what an interrupted update left. The caller holds the
// update lock, so no other update owns these folders.
func (i Installation) removeStaged() {
	entries, _ := os.ReadDir(i.Root)
	for _, entry := range entries {
		if entry.IsDir() && strings.HasPrefix(entry.Name(), stagedPrefix) {
			_ = os.RemoveAll(filepath.Join(i.Root, entry.Name()))
		}
	}
}

// writeFile replaces path atomically.
func writeFile(path string, data []byte, mode os.FileMode) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	temporary, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".*")
	if err != nil {
		return err
	}
	defer os.Remove(temporary.Name())
	_, err = temporary.Write(data)
	if err == nil {
		err = temporary.Chmod(mode)
	}
	if err == nil {
		err = temporary.Sync()
	}
	if closeErr := temporary.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	return os.Rename(temporary.Name(), path)
}

func readJSON(path string, value any) (bool, error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	if err := decoder.Decode(value); err != nil {
		return false, fmt.Errorf("%s: %w", filepath.Base(path), err)
	}
	return true, nil
}

func writeJSON(path string, value any) error {
	data, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		return err
	}
	return writeFile(path, append(data, '\n'), 0o600)
}
