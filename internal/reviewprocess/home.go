package reviewprocess

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// Login state the CLI keeps under HOME. Each run gets private copies, and a
// changed copy (a refreshed login) is written back atomically under a shared lease.
var sharedHomeFiles = []string{".coderabbit/auth.json", ".coderabbit/machine-id"}

const maxHomeFile = 1 << 20

// WithIsolatedHomes gives every CLI run its own HOME and XDG directories under
// root, so parallel runs never share caches, logs or statistics. Only the login
// files are copied from the configured HOME. A runner releases its own home
// only if no child started or owned-process cleanup succeeded. Startup does
// not sweep leftover names: neither a name nor an absent creator proves its
// provider group has stopped. An authorized operator may inspect and remove
// crash leftovers offline after verifying no process can still use them.
func WithIsolatedHomes(root string) Option {
	return func(r *Runner) error {
		if !filepath.IsAbs(root) || r.home == "" {
			return processError("configuration_invalid", false)
		}
		// Join cleans parent steps lexically. After a symlink that can select
		// the wrong shared login or put a run outside its designated root.
		for _, path := range []string{root, r.home} {
			if slices.Contains(strings.Split(filepath.ToSlash(path), "/"), "..") {
				return processError("configuration_invalid", false)
			}
		}
		cleanedRoot := filepath.Clean(root)
		if err := ensureHomeDirectories(cleanedRoot); err != nil {
			return processError("configuration_invalid", false)
		}
		if err := makeOwnedHomeDirectoryPrivate(cleanedRoot); err != nil {
			return processError("configuration_invalid", false)
		}

		r.homeRoot = cleanedRoot
		return nil
	}
}

// ensureHomeDirectories establishes owner access only on newly created
// directories. Existing shared-home directories keep their operator modes.
func ensureHomeDirectories(path string) error {
	info, err := os.Stat(path)
	if err == nil {
		if !info.IsDir() {
			return os.ErrInvalid
		}
		return nil
	}
	if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	parent := filepath.Dir(path)
	if parent == path {
		return err
	}
	if err := ensureHomeDirectories(parent); err != nil {
		return err
	}
	if err := os.Mkdir(path, 0o700); err != nil {
		if !errors.Is(err, os.ErrExist) {
			return err
		}
		info, err := os.Stat(path)
		if err != nil {
			return err
		}
		if !info.IsDir() {
			return os.ErrInvalid
		}
		return nil
	}
	return makeOwnedHomeDirectoryPrivate(path)
}

type runHome struct {
	dir    string
	shared string
	copied map[string][]byte
	absent map[string]bool
	linked map[string]bool
}

// removeRunHome runs only after the owned processes have stopped. If a
// read-only directory blocked removal, restore access to directories only.
// WalkDir does not descend into links, including links to the shared home.
func removeRunHome(dir string) error {
	if err := os.RemoveAll(dir); !errors.Is(err, fs.ErrPermission) {
		return err
	}
	if err := filepath.WalkDir(dir, func(path string, entry fs.DirEntry, err error) error {
		if err != nil || !entry.IsDir() {
			return err
		}
		return os.Chmod(path, 0o700)
	}); err != nil {
		return err
	}
	return os.RemoveAll(dir)
}

// prepareHome returns the child environment for one run and its release.
// Release keeps a changed login only after a clean exit.
func (r *Runner) prepareHome() ([]string, func(clean, removable bool), error) {
	env := append([]string(nil), r.env...)
	if r.homeRoot == "" {
		return env, func(bool, bool) {}, nil
	}
	suffix := make([]byte, 12)
	if _, err := rand.Read(suffix); err != nil {
		return nil, nil, err
	}
	h := runHome{dir: filepath.Join(r.homeRoot, "run-"+hex.EncodeToString(suffix)), shared: r.home, copied: map[string][]byte{}, absent: map[string]bool{}, linked: map[string]bool{}}
	if err := os.Mkdir(h.dir, 0o700); err != nil {
		return nil, nil, err
	}
	if err := makeOwnedHomeDirectoryPrivate(h.dir); err != nil {
		return nil, nil, err
	}
	cleanup := func() {
		if err := removeRunHome(h.dir); err != nil {
			slog.Warn("Isolated review home cleanup failed", "reason", "run_cleanup_failed")
		}
	}
	for _, name := range sharedHomeFiles {
		// Operator-configured login links can supply input, but they do
		// not confer permission to replace the link or write its target.
		target := filepath.Join(h.shared, name)
		linked, err := sharedLoginLink(target)
		if err != nil {
			cleanup()
			return nil, nil, err
		}
		h.linked[name] = linked
		data, err := readShared(target)
		if errors.Is(err, fs.ErrNotExist) {
			// Distinguish absence from an existing, dangling operator link.
			_, entryErr := os.Lstat(target)
			h.absent[name] = errors.Is(entryErr, fs.ErrNotExist)
			continue
		}
		if err == nil {
			err = writeAtomic(filepath.Join(h.dir, name), data)
		}
		if err != nil {
			cleanup()
			return nil, nil, err
		}
		h.copied[name] = data
	}
	overrides := map[string]string{"HOME": h.dir, "XDG_CACHE_HOME": filepath.Join(h.dir, ".cache"), "XDG_CONFIG_HOME": filepath.Join(h.dir, ".config"), "XDG_DATA_HOME": filepath.Join(h.dir, ".local", "share")}
	out := env[:0]
	for _, entry := range env {
		key, _, _ := strings.Cut(entry, "=")
		if _, ok := overrides[key]; !ok {
			out = append(out, entry)
		}
	}
	for key, value := range overrides {
		out = append(out, key+"="+value)
	}
	return out, func(clean, removable bool) {
		if !removable {
			slog.Warn("Isolated review home retained after uncertain process exit", "reason", "run_cleanup_unproven")
			return
		}
		defer cleanup()
		if !clean {
			return
		}
		// Keep a login the CLI refreshed during this run, but only when no
		// other run changed the shared copy meanwhile. Never delete one.
		// Report once after releasing the lock. Raw filesystem errors may
		// include private paths, so only record a bounded fixed classification.
		persistenceFailed, linkedRefresh := false, false
		defer func() {
			if persistenceFailed {
				slog.Warn("Isolated review home login writeback failed", "reason", "login_writeback_failed")
			}
			if linkedRefresh {
				slog.Warn("Isolated review home login refresh cannot update a read-only link", "reason", "login_writeback_link_read_only")
			}
		}()
		r.homeMu.Lock()
		defer r.homeMu.Unlock()
		var releaseLease func()
		defer func() {
			if releaseLease != nil {
				releaseLease()
			}
		}()
		for _, name := range sharedHomeFiles {
			data, err := readSmall(filepath.Join(h.dir, name))
			if err != nil {
				// A run that never had this file has nothing to keep.
				persistenceFailed = persistenceFailed || !errors.Is(err, fs.ErrNotExist)
				continue
			}
			if len(data) == 0 || bytes.Equal(data, h.copied[name]) || strings.HasSuffix(name, ".json") && !loginStillHeld(h.copied[name], data) {
				continue
			}
			target := filepath.Join(h.shared, name)
			if h.linked[name] {
				linkedRefresh = true
				continue
			}
			linked, err := sharedLoginLink(target)
			if err != nil {
				persistenceFailed = true
				continue
			}
			if linked {
				linkedRefresh = true
				continue
			}
			// Protect the check-and-publish together across cooperating
			// processes, including runners using separate isolated roots.
			if releaseLease == nil {
				releaseLease, err = acquireSharedLoginLease(h.shared)
				if err != nil {
					persistenceFailed = true
					return
				}
			}
			linked, err = sharedLoginLink(target)
			if err != nil {
				persistenceFailed = true
				continue
			}
			if linked {
				linkedRefresh = true
				continue
			}
			if h.absent[name] {
				// Publish a newly created login only if the shared directory
				// entry is still absent. A concurrent writer or symlink wins.
				if err := writeHomeFile(target, data, false); err != nil && !errors.Is(err, fs.ErrExist) {
					persistenceFailed = true
				}
				continue
			}
			current, err := readShared(target)
			if err != nil {
				if !errors.Is(err, fs.ErrNotExist) {
					persistenceFailed = true
				}
				continue
			}
			// A file that appeared during preparation was never copied, so it
			// belongs to another writer even while it is still empty.
			if original, copied := h.copied[name]; !copied || !bytes.Equal(current, original) {
				continue
			}
			if err := writeAtomic(target, data); err != nil {
				persistenceFailed = true
			}
		}
	}, nil
}

// Treat the login name and its immediate application directory as read-only
// when linked. HOME itself remains the trusted operator-selected location.
// These checks detect observed links; they are not an atomic pathname fence
// against concurrent external renames between a check and an ordinary write.
func sharedLoginLink(path string) (bool, error) {
	for _, name := range []string{filepath.Dir(path), path} {
		info, err := os.Lstat(name)
		if errors.Is(err, fs.ErrNotExist) {
			return false, nil
		}
		if err != nil {
			return false, err
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return true, nil
		}
	}
	return false, nil
}

func readShared(path string) ([]byte, error) {
	// Preserve readable operator-configured login links. The existing path
	// precheck rejects ordinary non-regular inputs; verify the opened object
	// too, then enforce the bound even if it grows during the read.
	info, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || info.Size() > maxHomeFile {
		return nil, errors.New("home file is not a small regular file")
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	info, err = f.Stat()
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || info.Size() > maxHomeFile {
		return nil, errors.New("home file is not a small regular file")
	}
	data, err := io.ReadAll(io.LimitReader(f, maxHomeFile+1))
	if err != nil {
		return nil, err
	}
	if len(data) > maxHomeFile {
		return nil, errors.New("home file is not a small regular file")
	}
	return data, nil
}

func readSmall(path string) ([]byte, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || info.Size() > maxHomeFile {
		return nil, errors.New("home file is not a small regular file")
	}
	return os.ReadFile(path)
}

func writeAtomic(path string, data []byte) error {
	return writeHomeFile(path, data, true)
}

func writeHomeFile(path string, data []byte, replace bool) error {
	if err := ensureHomeDirectories(filepath.Dir(path)); err != nil {
		return err
	}
	temp, err := os.CreateTemp(filepath.Dir(path), ".fc-home-*")
	if err != nil {
		return err
	}
	name := temp.Name()
	_, writeErr := temp.Write(data)
	syncErr := temp.Sync()
	closeErr := temp.Close()
	if err := errors.Join(writeErr, syncErr, closeErr, os.Chmod(name, 0o600)); err != nil {
		_ = os.Remove(name)
		return err
	}
	if !replace {
		defer os.Remove(name)
		return os.Link(name, path)
	}
	if err := os.Rename(name, path); err != nil {
		_ = os.Remove(name)
		return err
	}
	return nil
}

// loginStillHeld accepts a changed JSON login only when it is a complete
// object that keeps every credential field the copied login had. A run can
// end at any exit code, including a rate limit after rotating its refresh
// token, so the exit status does not decide write-back; this check does. A
// logged-out, truncated or emptied file never replaces a good login.
func loginStillHeld(copied, data []byte) bool {
	var next map[string]any
	if json.Unmarshal(data, &next) != nil || len(next) == 0 {
		return false
	}
	var previous map[string]any
	if json.Unmarshal(copied, &previous) != nil {
		return true // Nothing usable was there to protect.
	}
	return keepsFields(previous, next)
}

// keepsFields compares nested objects and arrays too: a credential may sit inside either.
func keepsFields(previous, next map[string]any) bool {
	for key, value := range previous {
		if !keepsField(value, next[key]) {
			return false
		}
	}
	return true
}

func keepsField(previous, next any) bool {
	switch was := previous.(type) {
	case string:
		now, ok := next.(string)
		return was == "" || ok && now != ""
	case float64:
		// JSON numbers and booleans may change value, but a missing or
		// differently typed scalar does not preserve the field.
		_, ok := next.(float64)
		return ok
	case bool:
		_, ok := next.(bool)
		return ok
	case map[string]any:
		// An absent or replaced object reads as empty, which loses its fields.
		now, _ := next.(map[string]any)
		return keepsFields(was, now)
	case []any:
		// Without a known array schema, preserve its existing positions and
		// recursively apply the same field-preservation rule to each value.
		now, _ := next.([]any)
		if len(now) < len(was) {
			return false
		}
		for i, value := range was {
			if !keepsField(value, now[i]) {
				return false
			}
		}
	}
	return true
}
