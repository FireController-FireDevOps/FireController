// Package clientupdate keeps one machine's installed fc, fcmcp and fc-wake
// matched to the service it uses. A new release is downloaded, checked, tried
// out and only then selected. The canonical contract is in the develop branch's
// docs/client-updates.md, not yet included in this staged slice.
package clientupdate

import (
	"archive/tar"
	"bufio"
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
	"log"
	"os"
	"path/filepath"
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
	// The package producer emits a small revision/platform/digest manifest.
	maxSourceManifestBytes = 64 << 10
	// Allow ordinary tar headers, padding and PAX metadata even at the file
	// count limit. Hidden extension entries consume this same budget.
	maxTarMetadataBytes = 64 << 20
	stagedPrefix        = ".staged-"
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

// RunningHelperIdentity returns kernel-backed file identity for the current
// process. An installed path or matching build revision cannot prove that
// identity: the same revision may have been replaced while a process runs.
func RunningHelperIdentity() (os.FileInfo, error) {
	return runningHelperIdentity(runtime.GOOS, os.Stat)
}

func runningHelperIdentity(goos string, stat func(string) (os.FileInfo, error)) (os.FileInfo, error) {
	if goos == "linux" {
		if actual, err := stat("/proc/self/exe"); err == nil {
			return actual, nil
		} else {
			return nil, fmt.Errorf("running wake-helper file identity unavailable: %w", err)
		}
	}
	return nil, fmt.Errorf("running wake-helper file identity unavailable on %s", goos)
}

// LocateHelper identifies only the dedicated installed wake helper, not the
// fc-wake binary contained in an ordinary managed client release. Only this
// pathname participates in helper trial bookkeeping and replacement.
func LocateHelper(executable string) (Installation, string, bool, error) {
	if !supported {
		return Installation{}, "", false, nil
	}
	if resolved, err := filepath.EvalSymlinks(executable); err == nil {
		executable = resolved
	}
	parent := filepath.Dir(executable)
	if filepath.Base(parent) != "wake" || filepath.Base(executable) != "fc-wake" {
		return Installation{}, "", false, nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return Installation{}, "", false, err
	}
	installation := Installation{Root: filepath.Dir(parent), Home: home}
	return installation, installation.helper(), true, nil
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
	file, err := os.Open(filepath.Join(directory, "source.json"))
	if err != nil {
		return errors.New("the bundle has no source manifest")
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, maxSourceManifestBytes+1))
	if err != nil {
		return errors.New("the bundle has no source manifest")
	}
	if len(data) > maxSourceManifestBytes {
		return errors.New("the bundle source manifest is too large")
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

var errTarBudget = errors.New("the bundle archive exceeds its decoded byte budget")

// tarReadBudget reports exhaustion as an error, not EOF (which archive/tar
// could mistake for a valid end of archive).
type tarReadBudget struct {
	reader    io.Reader
	remaining int64
}

func (r *tarReadBudget) Read(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	if r.remaining <= 0 {
		return 0, errTarBudget
	}
	if int64(len(p)) > r.remaining {
		p = p[:r.remaining]
	}
	n, err := r.reader.Read(p)
	r.remaining -= int64(n)
	return n, err
}

// extract unpacks regular files and folders only, inside directory.
func extract(ctx context.Context, archive io.Reader, directory string) error {
	return extractWithMetadataBudget(ctx, archive, directory, maxTarMetadataBytes)
}

func extractWithMetadataBudget(ctx context.Context, archive io.Reader, directory string, metadataBytes int64) error {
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
	// Charge every decoded read made by tar.Next, including internally
	// parsed PAX/GNU extension headers and padding, against one budget.
	budget := &tarReadBudget{reader: localArchiveReader{ctx: ctx, reader: unzipped}, remaining: metadataBytes}
	reader := tar.NewReader(budget)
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
		// Directory PAX headers can expose negative sizes even though
		// archive/tar treats them as bodyless. Check against the remaining
		// budget before addition so no header can reduce or overflow it.
		if header.Size < 0 || header.Size > maxInstalledBytes-total || files >= maxInstalledFiles {
			return errors.New("the bundle is larger than a client release can be")
		}
		total += header.Size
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
		// A validated regular entry has a separate payload allowance. Restore
		// the metadata budget after its body, even if a sparse entry consumed
		// fewer decoded bytes than its logical size.
		metadataRemaining := budget.remaining
		budget.remaining = header.Size
		_, err = io.Copy(file, localArchiveReader{ctx: ctx, reader: reader})
		budget.remaining = metadataRemaining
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
func (i Installation) prune(ctx context.Context) (int, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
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
		if err := ctx.Err(); err != nil {
			return 0, err
		}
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
	candidates := make(map[string]bool, len(releases))
	for _, r := range releases {
		candidates[r.name] = true
	}
	directories := i.launcherDirectories()
	log.Printf("client update: checking only launcher folders %q and %q before pruning; custom launcher folders are not available to this command. Ensure any launchers outside these folders no longer pin older releases before manual pruning.", directories[0], directories[1])
	references, err := i.launcherReferences(ctx, candidates)
	if err != nil {
		return 0, err // No deletion is safe with an incomplete reference census.
	}
	for name := range references {
		keep[name] = true
	}
	removed := 0
	for _, r := range releases {
		if err := ctx.Err(); err != nil {
			return removed, err
		}
		if !keep[r.name] {
			if err := os.RemoveAll(filepath.Join(i.Root, r.name)); err != nil {
				return removed, err
			}
			removed++
		}
	}
	return removed, ctx.Err()
}

func (i Installation) launcherDirectories() []string {
	return []string{filepath.Join(i.Home, ".local", "bin"), filepath.Join(i.Home, ".config", "firecontroller")}
}

const launcherReadBufferBytes = 16 << 10

func hexByte(b byte) bool {
	return b >= '0' && b <= '9' || b >= 'a' && b <= 'f' || b >= 'A' && b <= 'F'
}

// launcherReferences conservatively retains installed revisions named as
// stand-alone SHA tokens, including shell variables and relocated roots. An
// incomplete inspection never establishes that an older release is unused.
func (i Installation) launcherReferences(ctx context.Context, candidates map[string]bool) (map[string]bool, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	found := map[string]bool{}
	physicalRoot, err := filepath.EvalSymlinks(i.Root)
	if err != nil {
		return nil, fmt.Errorf("resolve managed release directory: %w", err)
	}
	physicalRoot, err = filepath.Abs(physicalRoot)
	if err != nil {
		return nil, err
	}
	managedBinary := func(path string) bool {
		absolute, err := filepath.Abs(path)
		if err != nil {
			return false
		}
		relative, err := filepath.Rel(physicalRoot, absolute)
		if err != nil || !filepath.IsLocal(relative) {
			return false
		}
		parts := strings.Split(relative, string(filepath.Separator))
		if len(parts) != 3 || !candidates[parts[0]] || parts[1] != "bin" {
			return false
		}
		for _, binary := range binaries {
			if parts[2] == binary {
				return true // Its resolved path already names this revision.
			}
		}
		return false
	}
	remember := func(revision string) {
		if candidates[revision] {
			found[revision] = true
		}
	}
	for _, directory := range i.launcherDirectories() {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if _, err := os.Lstat(directory); errors.Is(err, os.ErrNotExist) {
			continue // A genuinely absent declared root contains no launchers.
		} else if err != nil {
			return nil, fmt.Errorf("inspect launcher directory %s: %w", directory, err)
		}
		// WalkDir does not follow even its starting symlink. Resolve only
		// these declared roots, not arbitrary directories inside them.
		physical, err := filepath.EvalSymlinks(directory)
		if err != nil {
			return nil, fmt.Errorf("resolve launcher directory %s: %w", directory, err)
		}
		if info, err := os.Stat(physical); err != nil {
			return nil, fmt.Errorf("inspect launcher directory %s: %w", directory, err)
		} else if !info.IsDir() {
			return nil, fmt.Errorf("launcher directory %s is not a directory", directory)
		}
		err = filepath.WalkDir(physical, func(path string, entry os.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if err := ctx.Err(); err != nil {
				return err
			}
			switch {
			case entry.Type()&os.ModeSymlink != 0:
				// Inspect the link identity and resolved launcher contents,
				// without following a linked directory or reading a managed binary.
				target, err := os.Readlink(path)
				if err != nil {
					return err
				}
				if !filepath.IsAbs(target) {
					target = filepath.Join(filepath.Dir(path), target)
				}
				if err := scanLauncherRevisions(ctx, strings.NewReader(filepath.Clean(target)), remember); err != nil {
					return err
				}
				resolved, err := filepath.EvalSymlinks(path)
				if err != nil {
					return err
				}
				if err := scanLauncherRevisions(ctx, strings.NewReader(resolved), remember); err != nil {
					return err
				}
				info, err := os.Stat(resolved)
				if err != nil {
					return err
				}
				if !info.IsDir() && !managedBinary(resolved) {
					if err := inspectLauncher(ctx, resolved, remember); err != nil {
						return err
					}
				}
			case entry.Type().IsRegular():
				if err := inspectLauncher(ctx, path, remember); err != nil {
					return err
				}
			}
			return nil
		})
		if err != nil {
			return nil, fmt.Errorf("inspect launcher directory %s: %w", directory, err)
		}
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return found, nil
}

// scanLauncherRevisions scans complete hex runs, including those crossing buffer
// boundaries. Only exactly 40 lower-case hex digits count as a revision;
// longer digests and upper-case-adjacent fragments do not. Memory is bounded
// independently of the input length, and matches are consumed immediately.
func scanLauncherRevisions(ctx context.Context, input io.Reader, remember func(string)) error {
	reader := bufio.NewReaderSize(localArchiveReader{ctx: ctx, reader: input}, launcherReadBufferBytes)
	var token [40]byte
	length, lower := 0, true
	finish := func() {
		if length == len(token) && lower {
			remember(string(token[:]))
		}
		length, lower = 0, true
	}
	for {
		b, err := reader.ReadByte()
		if err == io.EOF {
			if err := ctx.Err(); err != nil {
				return err
			}
			finish()
			return nil
		}
		if err != nil {
			return err
		}
		if !hexByte(b) {
			finish()
			continue
		}
		if length < len(token) {
			token[length] = b
			if b >= 'A' && b <= 'F' {
				lower = false
			}
		}
		if length <= len(token) {
			length++ // Saturate once this run is too long to be a revision.
		}
	}
}

// Read only regular files. Unlike a whole-file buffer this can inspect large
// unrelated executables without blocking pruning unnecessarily. A changing
// length or incomplete read still prevents any release deletion.
func inspectLauncher(ctx context.Context, path string, remember func(string)) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	file, err := openLocalArchive(path)
	if err != nil {
		return fmt.Errorf("inspect launcher %s: %w", path, err)
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return fmt.Errorf("inspect launcher %s: %w", path, err)
	}
	remaining := &io.LimitedReader{R: file, N: info.Size()}
	if err := scanLauncherRevisions(ctx, remaining, remember); err != nil {
		return fmt.Errorf("read launcher %s: %w", path, err)
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	var extra [1]byte
	n, err := file.Read(extra[:])
	if err != nil && err != io.EOF {
		return fmt.Errorf("read launcher %s: %w", path, err)
	}
	if remaining.N != 0 || n != 0 || err != io.EOF {
		return fmt.Errorf("launcher %s changed size during inspection", path)
	}
	return ctx.Err()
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
