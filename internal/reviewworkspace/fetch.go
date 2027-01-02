package reviewworkspace

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

const fetchBudget = 60 * time.Second

type fetchBudgetKey struct{}

// WithFetchBudget sets the Git fetch budget for workspace work under ctx,
// from the operator's settings.review.git_fetch_seconds.
func WithFetchBudget(ctx context.Context, budget time.Duration) context.Context {
	if budget <= 0 {
		return ctx
	}
	return context.WithValue(ctx, fetchBudgetKey{}, budget)
}

func fetchBudgetFor(ctx context.Context) time.Duration {
	if budget, ok := ctx.Value(fetchBudgetKey{}).(time.Duration); ok {
		return budget
	}
	return fetchBudget
}

const fetchOutputLimit = 64 << 10

// Fetch provisions or refreshes this manager's private bare cache from one
// fixed GitHub repository URL. It fetches only the two caller-pinned commits;
// no remote refs, credentials, or provider metadata are retained.
func (m *Manager) Fetch(ctx context.Context, repositoryID int64, canonicalRepository, candidateSHA, baseSHA, token string) (result error) {
	if m == nil || ctx == nil || repositoryID <= 0 || !validCanonicalRepository(canonicalRepository) || !validSHA(candidateSHA) || !validSHA(baseSHA) || !validGitHubToken(token) {
		return errInput
	}
	cache, err := m.CachePath(repositoryID)
	if err != nil {
		return errInput
	}
	if m.fetchGate == nil {
		return errConfiguration
	}
	operationCtx, cancel := context.WithTimeout(ctx, fetchBudgetFor(ctx))
	defer cancel()
	defer func() {
		if result != nil && operationCtx.Err() != nil {
			result = errors.Join(result, operationCtx.Err())
		}
	}()
	if operationCtx.Err() != nil {
		return errMaterialize
	}
	m.cacheMu.Lock()
	m.fetchers++
	if m.stopMaintenance != nil {
		m.stopMaintenance(errCachesBusy)
	}
	m.cacheMu.Unlock()
	defer func() {
		m.cacheMu.Lock()
		m.fetchers--
		m.cacheMu.Unlock()
	}()
	select {
	case m.fetchGate <- struct{}{}:
		defer func() { <-m.fetchGate }()
	case <-operationCtx.Done():
		return errMaterialize
	}
	if operationCtx.Err() != nil || m.layout() != nil {
		return errMaterialize
	}

	if err := m.requireCacheWriterAvailable(repositoryID); err != nil {
		return err
	}
	qualified, err := m.readCacheWriterBaseline(repositoryID)
	if err != nil {
		return errCacheWriterUnproven
	}
	_, statErr := os.Lstat(cache)
	fresh := errors.Is(statErr, os.ErrNotExist)
	if fresh {
		if qualified {
			return errCacheWriterUnproven
		}
		if err = os.Mkdir(cache, 0o700); err != nil {
			return errMaterialize
		}
	} else if statErr != nil {
		return errConfiguration
	} else if !qualified {
		return errCacheWriterUnproven
	}
	if privateDirectory(cache, false) != nil {
		return errConfiguration
	}
	directory, err := os.Open(cache)
	if err != nil {
		return errMaterialize
	}
	entries, readErr := directory.ReadDir(1)
	closeErr := directory.Close()
	if readErr != nil && !errors.Is(readErr, io.EOF) || closeErr != nil {
		return errMaterialize
	}
	// Establish the writer protocol only for this fresh, still-empty cache.
	// An existing directory without a baseline is not evidence of quiescence.
	if fresh {
		if len(entries) != 0 {
			return errCacheWriterUnproven
		}
		if err := m.initializeCache(operationCtx, repositoryID, cache); err != nil {
			return err
		}
	} else {
		if len(entries) == 0 {
			return errCacheWriterUnproven
		}
		bare, verifyErr := m.fetchOutput(operationCtx, cache, "", "--git-dir="+cache, "rev-parse", "--is-bare-repository")
		if verifyErr != nil || bare != "true" {
			return errMaterialize
		}
	}
	gitDir := "--git-dir=" + cache

	if !m.completeFetchObjects(operationCtx, cache, gitDir, candidateSHA, baseSHA) {
		clearStoppedDownloads(cache)
		remote := "https://github.com/" + canonicalRepository + ".git"
		fetch := []string{gitDir, "fetch", "--no-tags", "--no-recurse-submodules", "--no-write-fetch-head", "--", remote, candidateSHA, baseSHA}
		if _, err = m.fetchPacked(operationCtx, repositoryID, cache, token, fetch...); err != nil {
			if errors.Is(err, errCacheWriterUnproven) {
				return err
			}
			// A download built on a missing file fails outright. An intact cache
			// means the failure was GitHub's or the network's: do not repeat it.
			if _, damaged := m.fetchOutput(operationCtx, cache, "", gitDir, "rev-list", "--objects", "--missing=error", "--quiet", "--all"); damaged == nil || operationCtx.Err() != nil {
				return errMaterialize
			}
		}
		if err != nil || !m.completeFetchObjects(operationCtx, cache, gitDir, candidateSHA, baseSHA) {
			// Git told GitHub it already has history whose files are damaged or
			// gone, so they were not sent. Download it all once instead.
			fetch = slices.Insert(fetch, 2, "--refetch")
			if _, err = m.fetchPacked(operationCtx, repositoryID, cache, token, fetch...); err != nil {
				if errors.Is(err, errCacheWriterUnproven) {
					return err
				}
				return errMaterialize
			}
			if !m.completeFetchObjects(operationCtx, cache, gitDir, candidateSHA, baseSHA) {
				return errMaterialize
			}
		}
	}
	// Fixed private refs let a genuinely new pinned fetch negotiate retained
	// ancestry. They never select source, track a remote branch or store a token.
	// The exact objects are already verified, so a pin that cannot be written,
	// such as behind a lock file left by a killed Git, must not refuse them.
	for _, pin := range []struct{ ref, sha string }{{"refs/firecontroller/cache/candidate", candidateSHA}, {"refs/firecontroller/cache/base", baseSHA}} {
		if _, err, _ := m.cacheWriterOutput(operationCtx, repositoryID, cache, "", gitDir, "update-ref", pin.ref, pin.sha); errors.Is(err, errCacheWriterUnproven) {
			return err
		}
	}
	return m.keepRecentPins(operationCtx, repositoryID, cache, gitDir, candidateSHA, baseSHA)
}

// initializeCache builds the bare repository beside the cache and renames it
// into place. Keep the fresh initialization hold until the complete cache is
// verified and its writer protocol baseline has been durably established.
func (m *Manager) initializeCache(ctx context.Context, repositoryID int64, cache string) error {
	attemptID := newCacheWriterAttemptID()
	if m.persistCacheWriterHold(repositoryID, attemptID) != nil {
		return errCacheWriterUnproven
	}
	candidate, err := m.prepareCacheWriterBaseline(repositoryID, attemptID)
	if err != nil {
		return errCacheWriterUnproven
	}
	staged, err := os.MkdirTemp(m.root, ".cache-init-")
	if err != nil {
		if m.rollbackCacheWriterInitialization(repositoryID, attemptID, cacheWriterConfirmedNotStarted, candidate) == nil {
			return errMaterialize
		}
		return errCacheWriterUnproven
	}
	confirmed := false
	defer func() {
		if confirmed {
			_ = os.RemoveAll(staged)
		}
	}()
	_, err, receipt := m.fetchOutputWithReceipt(ctx, m.root, "", "init", "--bare", "--template=", "--", staged)
	confirmed = receipt.writerCompletion == cacheWriterConfirmedAbsent || receipt.writerCompletion == cacheWriterConfirmedNotStarted
	if err != nil {
		if confirmed && m.rollbackCacheWriterInitialization(repositoryID, attemptID, receipt.writerCompletion, candidate) == nil {
			return errMaterialize
		}
		return errCacheWriterUnproven
	}
	if receipt.writerCompletion != cacheWriterConfirmedAbsent {
		return errCacheWriterUnproven
	}
	if privateDirectory(staged, false) != nil {
		return errors.Join(errCacheWriterUnproven, errConfiguration)
	}
	// Remove refuses anything but the empty placeholder.
	if os.Remove(cache) != nil || os.Rename(staged, cache) != nil {
		return errors.Join(errCacheWriterUnproven, errMaterialize)
	}
	bare, err := m.fetchOutput(ctx, cache, "", "--git-dir="+cache, "rev-parse", "--is-bare-repository")
	if err != nil || bare != "true" {
		return errors.Join(errCacheWriterUnproven, errMaterialize)
	}
	if m.establishCacheWriterBaseline(repositoryID, attemptID, receipt.writerCompletion, candidate) != nil ||
		m.settleCacheWriterHold(repositoryID, attemptID, receipt.writerCompletion) != nil {
		return errCacheWriterUnproven
	}
	return nil
}

// clearStoppedDownloads removes the partial packs of fetches that were killed.
// Git only prunes them once a cache holds many complete packs, so a download
// that keeps timing out would fill the disk. The caller holds the fetch gate
// and has established the absence of any retained writer hold.
func clearStoppedDownloads(cache string) {
	packs := filepath.Join(cache, "objects", "pack")
	entries, err := os.ReadDir(packs)
	if err != nil {
		return
	}
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), "tmp_") && entry.Type().IsRegular() {
			_ = os.Remove(filepath.Join(packs, entry.Name()))
		}
	}
}

// fetchPacked tracks only artifacts introduced by this serialized fetch attempt.
// Only a positive process-absence receipt permits attempt cleanup.
func (m *Manager) fetchPacked(ctx context.Context, repositoryID int64, cache, token string, args ...string) (string, error) {
	before := snapshotPackArtifacts(cache)
	output, err, receipt := m.cacheWriterOutput(ctx, repositoryID, cache, token, args...)
	if err != nil {
		removeNewPackArtifacts(before, receipt, isFetchKeep)
	}
	return output, err
}

type packArtifactSnapshot struct {
	cache string
	dir   os.FileInfo
	files map[string]struct{}
}

// packDirectory accepts only the existing real pack directory under the
// server-owned cache. The caller holds the same fetch gate as Git.
func packDirectory(cache string) (string, os.FileInfo, bool) {
	if privateDirectory(cache, false) != nil {
		return "", nil, false
	}
	objects := filepath.Join(cache, "objects")
	packs := filepath.Join(objects, "pack")
	for _, path := range []string{objects, packs} {
		info, err := os.Lstat(path)
		if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
			return "", nil, false
		}
		if path == packs {
			return packs, info, true
		}
	}
	return "", nil, false
}

func snapshotPackArtifacts(cache string) *packArtifactSnapshot {
	packs, dir, ok := packDirectory(cache)
	if !ok {
		return nil
	}
	entries, err := os.ReadDir(packs)
	if err != nil {
		return nil
	}
	files := make(map[string]struct{}, len(entries))
	for _, entry := range entries {
		// Preserve every pre-existing name, even if it was not a regular file.
		files[entry.Name()] = struct{}{}
	}
	return &packArtifactSnapshot{cache: cache, dir: dir, files: files}
}

func isRepackTemporary(name string) bool {
	if strings.HasPrefix(name, "tmp_pack_") {
		return true
	}
	// Git repack stages its own output with a decimal process ID, full
	// pack hash and one of the pack extensions. This predicate is used
	// only with the confirmed attempt's new-file snapshot.
	staged, ok := strings.CutPrefix(name, ".tmp-")
	if !ok {
		return false
	}
	pid, rest, ok := strings.Cut(staged, "-pack-")
	if !ok {
		return false
	}
	number, err := strconv.ParseInt(pid, 10, 32)
	if err != nil || number <= 0 || strconv.FormatInt(number, 10) != pid {
		return false
	}
	hash, extension, ok := strings.Cut(rest, ".")
	if !ok || !validSHA(hash) {
		return false
	}
	switch extension {
	case "pack", "idx", "rev", "mtimes", "bitmap", "promisor":
		return true
	default:
		return false
	}
}

func isFetchKeep(name string) bool {
	const prefix, suffix = "pack-", ".keep"
	return strings.HasPrefix(name, prefix) && strings.HasSuffix(name, suffix) &&
		validSHA(strings.TrimSuffix(strings.TrimPrefix(name, prefix), suffix))
}

func newPackArtifactNames(before map[string]struct{}, after []string, receipt fetchProcessReceipt, matches func(string) bool) []string {
	if !receipt.absent {
		return nil
	}
	var names []string
	for _, name := range after {
		if _, existed := before[name]; !existed && matches(name) {
			names = append(names, name)
		}
	}
	return names
}

// Never remove a pre-existing name, pack/index data, links, or a directory
// that changed during the command. An unknown receipt or failed snapshot
// leaves everything alone.
func removeNewPackArtifacts(before *packArtifactSnapshot, receipt fetchProcessReceipt, matches func(string) bool) {
	if !receipt.absent || before == nil {
		return
	}
	packs, dir, ok := packDirectory(before.cache)
	if !ok || !os.SameFile(before.dir, dir) {
		return
	}
	entries, err := os.ReadDir(packs)
	if err != nil {
		return
	}
	regular := make(map[string]os.FileInfo)
	var after []string
	for _, entry := range entries {
		info, err := entry.Info()
		if err == nil && info.Mode().IsRegular() {
			regular[entry.Name()] = info
			after = append(after, entry.Name())
		}
	}
	for _, name := range newPackArtifactNames(before.files, after, receipt, matches) {
		_, currentDir, ok := packDirectory(before.cache)
		if !ok || !os.SameFile(before.dir, currentDir) {
			return
		}
		path := filepath.Join(packs, name)
		info, err := os.Lstat(path)
		if err == nil && info.Mode().IsRegular() && os.SameFile(regular[name], info) {
			_ = os.Remove(path)
		}
	}
}

const (
	recentPinRefs  = "refs/firecontroller/cache/recent/"
	recentPinLimit = 32
)

// keepRecentPins remembers the newest pins under refs named by their commit.
// Pull requests on separate histories take turns in one cache; with only the
// latest pair to negotiate from, each turn downloaded the other history whole.
// It is best effort: losing one costs a larger download, never a wrong source.
func (m *Manager) keepRecentPins(ctx context.Context, repositoryID int64, cache, gitDir string, pins ...string) error {
	directory := filepath.Join(cache, filepath.FromSlash(recentPinRefs))
	now := time.Now()
	for _, sha := range pins {
		if ctx.Err() != nil {
			return nil
		}
		if _, err, _ := m.cacheWriterOutput(ctx, repositoryID, cache, "", gitDir, "update-ref", recentPinRefs+sha, sha); err != nil {
			if errors.Is(err, errCacheWriterUnproven) {
				return err
			}
			continue
		}
		// An unchanged ref is not rewritten, so mark this use explicitly.
		// A failed refresh must not prevent pruning other older pins.
		_ = os.Chtimes(filepath.Join(directory, sha), now, now)
	}
	if ctx.Err() != nil {
		return nil
	}
	entries, err := os.ReadDir(directory)
	if err != nil {
		return nil
	}
	type pin struct {
		name string
		used time.Time
	}
	kept := make([]pin, 0, len(entries))
	for _, entry := range entries {
		info, err := entry.Info()
		if err != nil {
			return nil
		}
		if lowerHex(entry.Name(), 40) {
			kept = append(kept, pin{entry.Name(), info.ModTime()})
		}
	}
	sort.Slice(kept, func(i, j int) bool {
		// Preserve the current comparison even if updating its ref or timestamp failed.
		left, right := slices.Contains(pins, kept[i].name), slices.Contains(pins, kept[j].name)
		if left != right {
			return left
		}
		return kept[i].used.After(kept[j].used)
	})
	for i := recentPinLimit; i < len(kept); i++ {
		if _, err, _ := m.cacheWriterOutput(ctx, repositoryID, cache, "", gitDir, "update-ref", "-d", recentPinRefs+kept[i].name); err != nil {
			if errors.Is(err, errCacheWriterUnproven) {
				return err
			}
			return nil
		}
	}
	return nil
}

func (m *Manager) completeFetchObjects(ctx context.Context, cache, gitDir, candidateSHA, baseSHA string) bool {
	shallow, err := m.fetchOutput(ctx, cache, "", gitDir, "rev-parse", "--is-shallow-repository")
	if err != nil || shallow != "false" {
		return false
	}
	for _, sha := range []string{candidateSHA, baseSHA} {
		commit, err := m.fetchOutput(ctx, cache, "", gitDir, "rev-parse", "--verify", sha+"^{commit}")
		if err != nil || commit != sha {
			return false
		}
	}
	// Quiet suppresses object/path output, but --missing=error still verifies
	// reachable blobs as well as commits/trees. No implicit partial-clone fetch.
	_, err = m.fetchOutput(ctx, cache, "", gitDir, "rev-list", "--objects", "--missing=error", "--quiet", candidateSHA, baseSHA)
	return err == nil
}

func validCanonicalRepository(value string) bool {
	if !utf8.ValidString(value) {
		return false
	}
	parts := strings.Split(value, "/")
	if len(parts) != 2 {
		return false
	}
	for _, part := range parts {
		if len(part) < 1 || len(part) > 100 || strings.Trim(part, ".") == "" {
			return false
		}
		for _, r := range part {
			if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '.' || r == '_' || r == '-') {
				return false
			}
		}
	}
	return true
}

func validGitHubToken(token string) bool {
	if len(token) > 256 || !utf8.ValidString(token) {
		return false
	}
	for _, r := range token {
		if unicode.IsSpace(r) || unicode.IsControl(r) {
			return false
		}
	}
	return true
}

func (m *Manager) fetchOutput(ctx context.Context, directory, token string, args ...string) (string, error) {
	return m.gitOutput(ctx, directory, token, nil, args...)
}

func (m *Manager) cacheWriterOutput(ctx context.Context, repositoryID int64, directory, token string, args ...string) (string, error, fetchProcessReceipt) {
	return m.withCacheWriterHold(repositoryID, func() (string, error, fetchProcessReceipt) {
		return m.fetchOutputWithReceipt(ctx, directory, token, args...)
	})
}

func (m *Manager) fetchOutputWithReceipt(ctx context.Context, directory, token string, args ...string) (string, error, fetchProcessReceipt) {
	var receipt fetchProcessReceipt
	output, err := m.gitOutputWithReceipt(ctx, directory, token, nil, &receipt, args...)
	return output, err, receipt
}

func (m *Manager) gitOutput(ctx context.Context, directory, token string, extraEnv []string, args ...string) (string, error) {
	return m.gitOutputWithReceipt(ctx, directory, token, extraEnv, nil, args...)
}

func (m *Manager) gitOutputWithReceipt(ctx context.Context, directory, token string, extraEnv []string, receipt *fetchProcessReceipt, args ...string) (result string, resultErr error) {
	if receipt != nil {
		*receipt = fetchProcessReceipt{}
	}
	commandCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	// Keep even small downloads packed so pack-count maintenance sees them.
	fixed := []string{"-c", "core.hooksPath=" + os.DevNull, "-c", "core.fsmonitor=false", "-c", "core.autocrlf=false", "-c", "gc.auto=0", "-c", "maintenance.auto=false", "-c", "credential.helper=", "-c", "http.followRedirects=false", "-c", "fetch.unpackLimit=1"}
	command := exec.CommandContext(commandCtx, m.git, append(fixed, args...)...)
	command.Dir = directory
	command.Env = append(append(append([]string(nil), m.env...), extraEnv...), "GIT_NO_LAZY_FETCH=1")
	if token != "" {
		basic := base64.StdEncoding.EncodeToString([]byte("x-access-token:" + token))
		command.Env = append(command.Env, "GIT_CONFIG_COUNT=1", "GIT_CONFIG_KEY_0=http.extraHeader", "GIT_CONFIG_VALUE_0=Authorization: Basic "+basic)
	}
	command.WaitDelay = time.Second
	cleanup := configureFetchProcess(command)
	runReturned := false
	defer func() {
		confirm := func() bool { return confirmFetchProcessAbsent(command) }
		finishFetchProcess(cleanup, confirm, receipt, resultErr != nil)
		recordCacheWriterCompletion(receipt, runReturned, command.Process != nil)
		qualifySuccessfulCacheWriter(receipt, runReturned, command.Process != nil, resultErr != nil, confirm)
	}()
	var stdout bytes.Buffer
	command.Stdout = &boundedWriter{writer: &stdout, remaining: fetchOutputLimit, cancel: cancel}
	command.Stderr = &boundedWriter{writer: ioDiscard{}, remaining: fetchOutputLimit, cancel: cancel}
	err := command.Run()
	runReturned = true
	if err != nil || commandCtx.Err() != nil {
		return "", errMaterialize
	}
	if !utf8.Valid(stdout.Bytes()) {
		return "", errMaterialize
	}
	return strings.TrimSuffix(stdout.String(), "\n"), nil
}

type ioDiscard struct{}

func (ioDiscard) Write(p []byte) (int, error) { return len(p), nil }
