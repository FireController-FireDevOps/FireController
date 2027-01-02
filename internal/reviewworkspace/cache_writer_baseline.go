package reviewworkspace

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
)

const cacheWriterBaselineMark = ".firecontroller-writer-baseline-v1-"
const cacheWriterBaselineGeneration = ".firecontroller-writer-baseline-v1.json"

type cacheWriterBaseline struct {
	Version   int
	CacheKey  string
	AttemptID string
}

// This volatile witness can only be produced for an empty private cache
// before an owned initialization starts. Restart cannot reconstruct it from
// the resulting directory or from an absent hold.
type cacheWriterBaselineCandidate struct {
	repositoryID int64
	attemptID    string
	parentPath   string
	parent       os.FileInfo
	emptyCache   os.FileInfo
}

func (r *cacheWriterHoldRoot) baselineName() string {
	return cacheWriterBaselineMark + r.key + ".json"
}

func (r *cacheWriterHoldRoot) readBaseline() (bool, error) {
	data, err := r.readMetadata(r.baselineName())
	if err != nil || data == nil {
		return false, err
	}
	var baseline cacheWriterBaseline
	if json.Unmarshal(data, &baseline) != nil || baseline.Version != cacheWriterHoldVersion ||
		baseline.CacheKey != r.key || !validID(baseline.AttemptID) || !r.current() {
		return false, errCacheWriterHeld
	}
	canonical, err := json.Marshal(&baseline)
	if err != nil || !bytes.Equal(data, canonical) {
		return false, errCacheWriterHeld
	}
	child, err := r.openBaselineGeneration()
	if err != nil {
		return false, err
	}
	defer child.root.Close()
	generation, err := child.readMetadata(cacheWriterBaselineGeneration)
	if err != nil || !bytes.Equal(generation, data) || !r.current() {
		return false, errCacheWriterHeld
	}
	return true, nil
}

// The generation copy exists only in a successfully initialized cache, never
// in an empty placeholder. A parent marker cannot qualify a replaced cache.
func (r *cacheWriterHoldRoot) openBaselineGeneration() (*cacheWriterHoldRoot, error) {
	path := filepath.Join(r.path, r.key)
	if !r.current() || privateDirectory(path, false) != nil {
		return nil, errCacheWriterHeld
	}
	root, err := r.root.OpenRoot(r.key)
	if err != nil {
		return nil, errCacheWriterHeld
	}
	info, err := root.Lstat(".")
	if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		_ = root.Close()
		return nil, errCacheWriterHeld
	}
	child := &cacheWriterHoldRoot{root: root, path: path, identity: info, key: r.key}
	if !child.current() || !r.current() {
		_ = root.Close()
		return nil, errCacheWriterHeld
	}
	return child, nil
}

// readCacheWriterBaseline distinguishes a qualified cache from legacy or
// unknown state. Absence is not evidence of writer termination.
func (m *Manager) readCacheWriterBaseline(repositoryID int64) (bool, error) {
	r, err := m.openCacheWriterHoldRoot(repositoryID)
	if err != nil {
		return false, err
	}
	defer r.root.Close()
	return r.readBaseline()
}

func (r *cacheWriterHoldRoot) inspectCacheDirectory() (os.FileInfo, bool, error) {
	path := filepath.Join(r.path, r.key)
	if !r.current() || privateDirectory(path, false) != nil {
		return nil, false, errCacheWriterHeld
	}
	before, err := r.root.Lstat(r.key)
	if err != nil || !before.IsDir() || before.Mode()&os.ModeSymlink != 0 {
		return nil, false, errCacheWriterHeld
	}
	f, err := r.root.Open(r.key)
	if err != nil {
		return nil, false, errCacheWriterHeld
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !os.SameFile(before, info) || !r.current() {
		return nil, false, errCacheWriterHeld
	}
	entries, readErr := f.ReadDir(1)
	if readErr != nil && !errors.Is(readErr, io.EOF) {
		return nil, false, errCacheWriterHeld
	}
	current, err := r.root.Lstat(r.key)
	if err != nil || !os.SameFile(info, current) || !r.current() {
		return nil, false, errCacheWriterHeld
	}
	return info, len(entries) == 0 && errors.Is(readErr, io.EOF), nil
}

func (r *cacheWriterHoldRoot) matchesInitialization(attemptID string) bool {
	hold, err := r.read()
	return err == nil && hold != nil && hold.AttemptID == attemptID
}

// prepareCacheWriterBaseline runs under the cache gate, after reserving the
// exact initialization hold and before any initialization command.
func (m *Manager) prepareCacheWriterBaseline(repositoryID int64, attemptID string) (*cacheWriterBaselineCandidate, error) {
	r, err := m.openCacheWriterHoldRoot(repositoryID)
	if err != nil {
		return nil, err
	}
	defer r.root.Close()
	known, err := r.readBaseline()
	if err != nil || known || !r.matchesInitialization(attemptID) {
		return nil, errCacheWriterHeld
	}
	info, empty, err := r.inspectCacheDirectory()
	if err != nil || !empty {
		return nil, errCacheWriterHeld
	}
	return &cacheWriterBaselineCandidate{
		repositoryID: repositoryID,
		attemptID:    attemptID,
		parentPath:   r.path,
		parent:       r.identity,
		emptyCache:   info,
	}, nil
}

// establishCacheWriterBaseline is only for a successfully verified fresh
// initialization and its positive owned-process absence receipt. The
// pre-initialization witness proves the authorized starting cache was empty;
// the resulting private directory must be a new nonempty directory. The
// caller additionally verifies successful Git initialization before calling
// this method. A missing or mismatched witness never authorizes legacy data.
func (m *Manager) establishCacheWriterBaseline(repositoryID int64, attemptID string, completion cacheWriterCompletion, candidate *cacheWriterBaselineCandidate) error {
	if candidate == nil || candidate.repositoryID != repositoryID ||
		candidate.attemptID != attemptID || completion != cacheWriterConfirmedAbsent {
		return errCacheWriterHeld
	}
	r, err := m.openCacheWriterHoldRoot(repositoryID)
	if err != nil {
		return err
	}
	defer r.root.Close()
	if r.path != candidate.parentPath || !os.SameFile(r.identity, candidate.parent) ||
		!r.matchesInitialization(attemptID) {
		return errCacheWriterHeld
	}
	known, err := r.readBaseline()
	if err != nil || known {
		return errCacheWriterHeld
	}
	info, empty, err := r.inspectCacheDirectory()
	if err != nil || empty || os.SameFile(info, candidate.emptyCache) {
		return errCacheWriterHeld
	}
	encoded, err := json.Marshal(&cacheWriterBaseline{
		Version:   cacheWriterHoldVersion,
		CacheKey:  r.key,
		AttemptID: attemptID,
	})
	if err != nil {
		return errCacheWriterHeld
	}
	child, err := r.openBaselineGeneration()
	if err != nil {
		return err
	}
	defer child.root.Close()
	if !os.SameFile(info, child.identity) || child.writeMetadata(cacheWriterBaselineGeneration, encoded) != nil ||
		!child.current() || !r.current() {
		return errCacheWriterHeld
	}
	// A crash between copies leaves an unqualified baseline and the hold.
	return r.writeMetadata(r.baselineName(), encoded)
}

// rollbackCacheWriterInitialization restores an absent, unqualified cache
// only for the same initialization witness after its writer is known stopped.
// The caller retains the shared cache gate throughout; no existing cache
// generation or retained artifact is eligible for this rollback.
func (m *Manager) rollbackCacheWriterInitialization(repositoryID int64, attemptID string, completion cacheWriterCompletion, candidate *cacheWriterBaselineCandidate) error {
	if candidate == nil || candidate.repositoryID != repositoryID || candidate.attemptID != attemptID ||
		candidate.parent == nil || candidate.emptyCache == nil ||
		(completion != cacheWriterConfirmedAbsent && completion != cacheWriterConfirmedNotStarted) {
		return errCacheWriterHeld
	}
	r, err := m.openCacheWriterHoldRoot(repositoryID)
	if err != nil {
		return err
	}
	defer r.root.Close()
	if r.path != candidate.parentPath || !os.SameFile(r.identity, candidate.parent) ||
		!r.matchesInitialization(attemptID) {
		return errCacheWriterHeld
	}
	known, err := r.readBaseline()
	if err != nil || known {
		return errCacheWriterHeld
	}
	info, empty, err := r.inspectCacheDirectory()
	if err != nil || !empty || !os.SameFile(info, candidate.emptyCache) || !r.current() {
		return errCacheWriterHeld
	}
	// This is the exact empty directory witnessed before initialization,
	// not the staged Git directory or an unqualified pre-existing cache.
	// Remove only this directory under the verified parent; never recurse.
	if err := r.root.Remove(r.key); err != nil {
		return errCacheWriterHeld
	}
	if _, err := r.root.Lstat(r.key); !errors.Is(err, os.ErrNotExist) || !r.current() || r.syncDirectory() != nil {
		return errCacheWriterHeld
	}
	// Keep the original hold until the placeholder removal is durable.
	return r.settle(attemptID, completion)
}
