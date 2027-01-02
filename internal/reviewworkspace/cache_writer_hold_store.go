package reviewworkspace

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"runtime"
)

// The caller owns the existing cache-operation serialization for all marker
// reads and transitions. The marker is private controller metadata in the
// verified cache parent, not Git configuration and not authority to remove any cache artifact.
const cacheWriterHoldMark = ".firecontroller-writer-hold-v1-"
const cacheWriterHoldMaxBytes = 1024

var errCacheWriterHeld = errors.New("review cache writer disposition unavailable")

type cacheWriterHoldRoot struct {
	root     *os.Root
	path     string
	identity os.FileInfo
	key      string
}

func (m *Manager) openCacheWriterHoldRoot(repositoryID int64) (*cacheWriterHoldRoot, error) {
	if m == nil || m.layout() != nil {
		return nil, errCacheWriterHeld
	}
	cache, err := m.CachePath(repositoryID)
	if err != nil {
		return nil, errCacheWriterHeld
	}
	path := filepath.Dir(cache)
	if privateDirectory(path, false) != nil {
		return nil, errCacheWriterHeld
	}
	root, err := os.OpenRoot(path)
	if err != nil {
		return nil, errCacheWriterHeld
	}
	info, err := root.Lstat(".")
	if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 ||
		runtime.GOOS != "windows" && info.Mode().Perm()&0o077 != 0 {
		_ = root.Close()
		return nil, errCacheWriterHeld
	}
	owned := &cacheWriterHoldRoot{root: root, path: path, identity: info, key: filepath.Base(cache)}
	if !owned.current() {
		_ = root.Close()
		return nil, errCacheWriterHeld
	}
	return owned, nil
}

func (r *cacheWriterHoldRoot) current() bool {
	if privateDirectory(r.path, false) != nil {
		return false
	}
	info, err := os.Lstat(r.path)
	return err == nil && os.SameFile(r.identity, info)
}

func (r *cacheWriterHoldRoot) markerName() string {
	return cacheWriterHoldMark + r.key + ".json"
}

func (r *cacheWriterHoldRoot) readMetadata(name string) ([]byte, error) {
	if !r.current() {
		return nil, errCacheWriterHeld
	}
	info, err := r.root.Lstat(name)
	if errors.Is(err, os.ErrNotExist) && r.current() {
		return nil, nil
	}
	if err != nil || !info.Mode().IsRegular() || info.Size() <= 0 ||
		info.Size() > cacheWriterHoldMaxBytes ||
		runtime.GOOS != "windows" && info.Mode().Perm()&0o077 != 0 {
		return nil, errCacheWriterHeld
	}
	f, err := r.root.Open(name)
	if err != nil {
		return nil, errCacheWriterHeld
	}
	defer f.Close()
	opened, err := f.Stat()
	if err != nil || !os.SameFile(info, opened) || !r.current() {
		return nil, errCacheWriterHeld
	}
	data, err := io.ReadAll(io.LimitReader(f, cacheWriterHoldMaxBytes+1))
	if err != nil || len(data) > cacheWriterHoldMaxBytes {
		return nil, errCacheWriterHeld
	}
	return data, nil
}

func (r *cacheWriterHoldRoot) read() (*cacheWriterHold, error) {
	data, err := r.readMetadata(r.markerName())
	if err != nil || data == nil {
		return nil, err
	}
	var hold cacheWriterHold
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if decoder.Decode(&hold) != nil || decoder.Decode(new(any)) != io.EOF ||
		hold.Version != cacheWriterHoldVersion || hold.CacheKey != r.key ||
		!validID(hold.AttemptID) || !r.current() {
		return nil, errCacheWriterHeld
	}
	canonical, err := json.Marshal(&hold)
	if err != nil || !bytes.Equal(data, canonical) {
		return nil, errCacheWriterHeld
	}
	return &hold, nil
}

// readCacheWriterHold returns nil,nil only for marker absence in the verified
// private repositories parent. The caller separately checks the cache itself;
// a hold survives initialization or replacement of an empty cache directory.
// Errors, including malformed or unsupported markers, refuse reuse.
func (m *Manager) readCacheWriterHold(repositoryID int64) (*cacheWriterHold, error) {
	r, err := m.openCacheWriterHoldRoot(repositoryID)
	if err != nil {
		return nil, err
	}
	defer r.root.Close()
	return r.read()
}

// persistCacheWriterHold atomically reserves the marker name without overwriting
// an earlier claim. File and directory durability precede writer dispatch.
// Interrupted creation deliberately leaves a refusal marker, even if incomplete.
func (m *Manager) persistCacheWriterHold(repositoryID int64, attemptID string) error {
	if !validID(attemptID) {
		return errCacheWriterHeld
	}
	r, err := m.openCacheWriterHoldRoot(repositoryID)
	if err != nil {
		return err
	}
	defer r.root.Close()
	previous, err := r.read()
	if err != nil {
		return err
	}
	hold, begun := beginCacheWriter(previous, r.key, attemptID)
	if !begun || !r.current() {
		return errCacheWriterHeld
	}
	encoded, err := json.Marshal(hold)
	if err != nil || len(encoded) > cacheWriterHoldMaxBytes {
		return errCacheWriterHeld
	}
	return r.writeMetadata(r.markerName(), encoded)
}

func (r *cacheWriterHoldRoot) writeMetadata(name string, encoded []byte) error {
	if len(encoded) == 0 || len(encoded) > cacheWriterHoldMaxBytes || !r.current() {
		return errCacheWriterHeld
	}
	f, err := r.root.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return errCacheWriterHeld
	}
	n, writeErr := f.Write(encoded)
	syncErr := f.Sync()
	closeErr := f.Close()
	if n != len(encoded) || errors.Join(writeErr, syncErr, closeErr) != nil ||
		!r.current() || r.syncDirectory() != nil {
		return errCacheWriterHeld
	}
	return nil
}

// settleCacheWriterHold removes only its exact original marker after the
// caller has confirmed writer absence or confirmed it never started.
func (m *Manager) settleCacheWriterHold(repositoryID int64, attemptID string, completion cacheWriterCompletion) error {
	r, err := m.openCacheWriterHoldRoot(repositoryID)
	if err != nil {
		return err
	}
	defer r.root.Close()
	return r.settle(attemptID, completion)
}

func (r *cacheWriterHoldRoot) settle(attemptID string, completion cacheWriterCompletion) error {
	hold, err := r.read()
	if err != nil {
		return err
	}
	_, cleared := settleCacheWriter(hold, r.key, attemptID, completion)
	if !cleared || !r.current() || r.root.Remove(r.markerName()) != nil {
		return errCacheWriterHeld
	}
	if !r.current() || r.syncDirectory() != nil {
		return errCacheWriterHeld
	}
	return nil
}

func (r *cacheWriterHoldRoot) syncDirectory() error {
	f, err := r.root.Open(".")
	if err != nil {
		return errCacheWriterHeld
	}
	syncErr := f.Sync()
	// Match the existing repository metadata directory-sync convention:
	// file contents are synced; Windows does not support every directory flush.
	if runtime.GOOS == "windows" {
		syncErr = nil
	}
	return errors.Join(syncErr, f.Close())
}
