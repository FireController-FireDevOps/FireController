package offsite

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/backup"
	"github.com/FireController-FireDevOps/FireController/internal/backupphase"
	"github.com/FireController-FireDevOps/FireController/internal/core"
	"github.com/FireController-FireDevOps/FireController/internal/strictjson"
)

// BatchConfig explicitly opts a finite set of destinations into serial work.
// Destination configurations and their durable ownership ledgers stay separate.
type BatchConfig struct {
	health       *batchHealth
	PhaseLease   string   `json:"phase_lease,omitempty"`
	Version      int      `json:"version"`
	StateDir     string   `json:"state_dir"`
	Configs      []string `json:"configs"`
	MinFreeBytes int64    `json:"min_free_bytes"`
	configPath   string
}
type BatchDestinationResult struct {
	Index  int    `json:"index"`
	Result Result `json:"result"`
	Reason string `json:"reason,omitempty"`
}
type BatchResult struct {
	State        string                   `json:"state,omitempty"`
	Destinations []BatchDestinationResult `json:"destinations"`
}

type batchPreparation struct {
	started     func()
	settled     bool // this destination's terminal attempt was saved
	deployStop  bool // deploy interrupted this destination before it could settle
	destination int
	work        string
	archive     string
	selected    *backup.InspectedSource
	receipt     *Receipt
	floor       int64
	space       func(string) (uint64, error)
	verified    map[Receipt]bool
}

func (p *batchPreparation) selectSource(ctx context.Context, c Config) (backup.Summary, error) {
	if ctx.Err() != nil {
		return backup.Summary{}, stoppedTransfer(ctx)
	}
	if p.selected != nil {
		return p.selected.Summary, nil
	}
	finish := beginBatchPhase(ctx, p.destination, "source_inspection")
	entries, err := sourceBundleEntries(ctx, c)
	if err != nil {
		finish(err)
		return backup.Summary{}, err
	}
	s, err := inspectNewest(ctx, c, entries)
	finish(err)
	if err != nil {
		return s.Summary, err
	}
	p.selected = &s
	return s.Summary, nil
}
func (p *batchPreparation) linkArchive(ctx context.Context, s backup.InspectedSource, target string, c Config) (Receipt, error) {
	archive := p.archive
	if p.receipt == nil {
		if err := p.admit(p.work, c.MaxBundleBytes); err != nil {
			return Receipt{}, err
		}
		attempt, err := os.MkdirTemp(p.work, "archive-")
		if err != nil {
			return Receipt{}, failure("offsite_storage_unavailable")
		}
		// Use a new exclusive name for each attempt. Cleanup refusal cannot
		// make the next eligible destination reuse the abandoned filename.
		defer func() {
			if p.receipt == nil {
				_ = os.RemoveAll(attempt)
			}
		}()
		archive = filepath.Join(attempt, "shared.tar.gz")
		finishPack := beginBatchPhase(ctx, p.destination, "archive_pack")
		r, err := packVerified(ctx, s.Summary, archive, c)
		finishPack(err)
		if err != nil {
			return r, err
		}
		stage, err := os.MkdirTemp(attempt, "inspect-")
		if err != nil {
			return Receipt{}, failure("offsite_storage_unavailable")
		}
		finishValidation := beginBatchPhase(ctx, p.destination, "archive_validation")
		err = p.validatePackedSource(ctx, archive, stage, r, c, s)
		finishValidation(err)
		cleanup := os.RemoveAll(stage)
		if err != nil {
			return Receipt{}, err
		}
		if cleanup != nil {
			return Receipt{}, failure("offsite_storage_unavailable")
		}
		p.archive, p.receipt = archive, &r
	}
	if ctx.Err() != nil {
		return Receipt{}, stoppedTransfer(ctx)
	}
	// A hard link is the destination's durable reference. Renaming/removing one
	// provider's spool never removes another provider's pending bytes. Fail closed
	// across filesystems rather than silently multiplying archive storage.
	if err := os.Link(archive, target); err != nil {
		return Receipt{}, batchArchiveLinkFailure(err)
	}
	if syncDir(filepath.Dir(target)) != nil {
		return Receipt{}, failure("offsite_storage_unavailable")
	}
	return *p.receipt, nil
}
func pathsOverlap(a, b string) bool {
	return pathsOverlapResolved(a, b, resolveBatchPrefix, resolveBatchPrefix)
}

// Only the configured source may have one dangling symlink boundary. Prove
// its intended target disjoint without weakening mutation-path validation.
func sourcePathOverlaps(source, other string) bool {
	return pathsOverlapResolved(source, other, resolveSourcePrefix, resolveBatchPrefix)
}

func resolveSourcePrefix(path string) (string, bool) {
	return resolveBatchPrefixWithSourceLink(path, true)
}

func resolveDanglingSourceLink(path string) (string, bool) {
	parent, err := filepath.EvalSymlinks(filepath.Dir(path))
	if err != nil {
		return "", false
	}
	target, err := os.Readlink(filepath.Join(parent, filepath.Base(path)))
	if err != nil {
		return "", false
	}
	// Leading current-directory components are relative to the link's
	// parent. Don't strip one if the remainder could change the volume
	// or turn into an absolute path.
	for len(target) > 2 && target[0] == '.' && os.IsPathSeparator(target[1]) &&
		!os.IsPathSeparator(target[2]) && filepath.VolumeName(target[2:]) == "" {
		target = target[2:]
	}
	// Removing only trailing separators preserves the directory target.
	for len(target) > len(filepath.VolumeName(target))+1 && os.IsPathSeparator(target[len(target)-1]) {
		target = target[:len(target)-1]
	}
	if target != filepath.Clean(target) {
		return "", false
	}
	if !filepath.IsAbs(target) {
		if filepath.VolumeName(target) != "" || os.IsPathSeparator(target[0]) {
			return "", false
		}
		target = filepath.Join(parent, target)
	}
	// Keep the target walker strict: no second dangling link or cycle.
	return resolveBatchPrefix(filepath.Clean(target))
}

func pathsOverlapResolved(a, b string, resolveA, resolveB func(string) (string, bool)) bool {
	if a == "" || b == "" {
		return false
	}
	if pathWithin(a, b) || pathWithin(b, a) {
		return true
	}
	a, okA := resolveA(a)
	b, okB := resolveB(b)
	if !okA || !okB {
		// An unresolved alias is not proof that scratch and operator data are disjoint.
		return true
	}
	if pathWithin(a, b) || pathWithin(b, a) {
		return true
	}
	// Existing case aliases (and other aliases to the same inode) can have
	// different string spellings. Compare actual existing path ancestors.
	aa, bb := pathAncestors(a), pathAncestors(b)
	for i, x := range aa {
		for j, y := range bb {
			if !os.SameFile(x.info, y.info) {
				continue
			}
			if pathWithin(x.tail, y.tail) || pathWithin(y.tail, x.tail) {
				return true
			}
			// Uncreated names reveal no lookup semantics. Linux can
			// case-fold per directory, so only trust real identity and
			// conservatively reject case aliases at either unresolved
			// boundary. Known distinct existing ancestors stay distinct.
			if (i == 0 && x.missing || j == 0 && y.missing) &&
				(foldedPathWithin(x.tail, y.tail) || foldedPathWithin(y.tail, x.tail)) {
				return true
			}
		}
	}
	return false
}

func resolveBatchPrefix(path string) (string, bool) {
	return resolveBatchPrefixWithSourceLink(path, false)
}

func resolveBatchPrefixWithSourceLink(path string, allowSourceLink bool) (string, bool) {
	var tail []string
	for {
		resolved, err := filepath.EvalSymlinks(path)
		if err != nil {
			if !errors.Is(err, os.ErrNotExist) {
				return "", false
			}
			info, statErr := os.Lstat(path)
			switch {
			case errors.Is(statErr, os.ErrNotExist):
				parent := filepath.Dir(path)
				if parent == path {
					return "", false
				}
				tail = append(tail, filepath.Base(path))
				path = parent
				continue
			case statErr == nil && allowSourceLink && info.Mode()&os.ModeSymlink != 0:
				var ok bool
				resolved, ok = resolveDanglingSourceLink(path)
				if !ok {
					return "", false
				}
			default:
				return "", false
			}
		}
		for i := len(tail) - 1; i >= 0; i-- {
			resolved = filepath.Join(resolved, tail[i])
		}
		return resolved, true
	}
}

func pathWithin(path, root string) bool {
	if root == "." || path == root {
		return true
	}
	if !strings.HasSuffix(root, string(filepath.Separator)) {
		root += string(filepath.Separator)
	}
	return strings.HasPrefix(path, root)
}

// Compare whole path components, not a byte prefix: Unicode case-equivalent
// components can contain different byte counts.
func foldedPathWithin(path, root string) bool {
	if root == "." {
		return true
	}
	path, root = filepath.ToSlash(path), filepath.ToSlash(root)
	for {
		part, pathTail, pathMore := strings.Cut(path, "/")
		expected, rootTail, rootMore := strings.Cut(root, "/")
		if !strings.EqualFold(part, expected) {
			return false
		}
		if !rootMore {
			return true
		}
		if !pathMore {
			return false
		}
		path, root = pathTail, rootTail
	}
}

type existingAncestor struct {
	info    os.FileInfo
	tail    string
	missing bool
}

func pathAncestors(path string) []existingAncestor {
	var out []existingAncestor
	missing := false
	for parent := path; ; parent = filepath.Dir(parent) {
		if info, err := os.Stat(parent); err == nil {
			// dir and path came from the same clean absolute path.
			tail, _ := filepath.Rel(parent, path)
			out = append(out, existingAncestor{info, tail, missing})
		} else {
			missing = true
		}
		if filepath.Dir(parent) == parent {
			return out
		}
	}
}

// LoadBatchConfiguration reads the batch and its provider configurations using
// the same validation as PushBatch, without creating directories, acquiring
// locks, reading credential contents, executing transports or contacting remotes.
// Returned paths describe dependencies, not verified executable provenance or
// recovery compatibility. Callers must not treat this as installation readiness.
func LoadBatchConfiguration(path string) (BatchConfig, []Config, error) {
	b, configs, err := loadBatchConfiguration(path)
	if err != nil {
		return BatchConfig{}, nil, err
	}
	if err := validateBatchConfiguration(b, configs); err != nil {
		return BatchConfig{}, nil, err
	}
	return b, configs, nil
}

// loadBatchConfiguration preserves runtime parsing before context admission;
// cross-configuration validation follows the context check in pushBatch.
func loadBatchConfiguration(path string) (BatchConfig, []Config, error) {
	var b BatchConfig
	if !absolute(path) {
		return BatchConfig{}, nil, failure("offsite_configuration_invalid")
	}
	raw, err := privateRead(path, 16<<10)
	if err != nil {
		return BatchConfig{}, nil, err
	}
	if strictjson.Decode(raw, &b) != nil || b.Version != 1 || !absolute(b.StateDir) || len(b.Configs) < 1 || len(b.Configs) > 8 || b.MinFreeBytes <= 0 || b.MinFreeBytes > maxBundleBytes || pathsOverlap(b.StateDir, path) {
		return BatchConfig{}, nil, failure("offsite_configuration_invalid")
	}
	b.configPath = path
	configs := make([]Config, len(b.Configs))
	for i, path := range b.Configs {
		if !absolute(path) {
			return BatchConfig{}, nil, failure("offsite_configuration_invalid")
		}
		c, e := loadConfig(path)
		if e != nil {
			return BatchConfig{}, nil, e
		}
		configs[i] = c
	}
	return b, configs, nil
}
func PushBatch(ctx context.Context, path string) (BatchResult, error) {
	b, configs, err := loadBatchConfiguration(path)
	if err != nil {
		return BatchResult{}, err
	}
	b.health = loadBatchHealth(b)
	return pushBatch(ctx, b, configs, nil)
}

// canonicalBatchWorkspaceOwner binds shared scratch to the full destination set without
// changing per-destination bindings or the requested execution order.
func canonicalBatchWorkspaceOwner(b BatchConfig, configs []Config) Config {
	members := make([][3]string, len(configs))
	for i, c := range configs {
		members[i] = [3]string{b.Configs[i], binding(c), c.StateDir}
	}
	sort.Slice(members, func(i, j int) bool { return members[i][0] < members[j][0] })
	body, _ := json.Marshal(members)
	sum := sha256.Sum256(body)
	return Config{StateDir: b.StateDir, InstanceID: configs[0].InstanceID, SourceRoot: configs[0].SourceRoot, Remote: "batch-v2:" + hex.EncodeToString(sum[:])}
}

// Retain v1 only for an otherwise empty, unpublished creation remnant.
func legacyBatchPendingOwner(paths []string, first Config) string {
	body, _ := json.Marshal(paths)
	sum := sha256.Sum256(body)
	first.Remote = "batch:" + hex.EncodeToString(sum[:])
	return binding(first)
}

func batchPaths(b BatchConfig, configs []Config) (mutable, protected []string) {
	mutable = []string{b.StateDir}
	protected = append([]string{}, b.Configs...)
	if b.configPath != "" {
		protected = append(protected, b.configPath)
	}
	for _, c := range configs {
		mutable = append(mutable, c.StateDir)
		protected = append(protected, c.RcloneConfig, c.RcloneBinary)
	}
	return mutable, protected
}

// validateBatchConfiguration is shared by read-only inspection and execution.
func validateBatchConfiguration(b BatchConfig, configs []Config) error {
	if len(configs) == 0 || len(configs) > 8 || len(configs) != len(b.Configs) || !absolute(b.StateDir) || b.MinFreeBytes <= 0 || b.MinFreeBytes > maxBundleBytes {
		return failure("offsite_configuration_invalid")
	}
	for i, c := range configs {
		if c.SourceRoot != configs[0].SourceRoot || c.InstanceID != configs[0].InstanceID || c.MaxBundleBytes != configs[0].MaxBundleBytes || sourcePathOverlaps(c.SourceRoot, b.StateDir) || pathsOverlap(b.StateDir, c.StateDir) || pathsOverlap(b.StateDir, b.Configs[i]) || pathsOverlap(b.StateDir, c.RcloneConfig) || pathsOverlap(b.StateDir, c.RcloneBinary) {
			return failure("offsite_configuration_invalid")
		}
		for j := 0; j < i; j++ {
			if pathsOverlap(c.StateDir, configs[j].StateDir) || binding(c) == binding(configs[j]) || sameRemoteCredential(c, configs[j]) {
				return failure("offsite_configuration_invalid")
			}
		}
	}
	// Every mutable workspace must be disjoint from every protected input,
	// not just its own configuration. A provider can otherwise reclaim another
	// provider's credentials (or the top-level batch config) before using them.
	mutable, protected := batchPaths(b, configs)
	for _, dir := range mutable {
		for _, path := range protected {
			if pathsOverlap(dir, path) {
				return failure("offsite_configuration_invalid")
			}
		}
	}
	if b.PhaseLease != "" {
		if backupphase.ValidatePath(b.PhaseLease) != nil {
			return failure("offsite_configuration_invalid")
		}
		if sourcePathOverlaps(configs[0].SourceRoot, b.PhaseLease) {
			return failure("offsite_configuration_invalid")
		}
		for _, input := range append(mutable, protected...) {
			if pathsOverlap(input, b.PhaseLease) {
				return failure("offsite_configuration_invalid")
			}
		}
	}
	return nil
}

// A credential-file alias must not create a second ownership ledger for the
// same selector. Keep the persisted binding keyed by its original path.
func sameRemoteCredential(a, b Config) bool {
	an, ap, aok := strings.Cut(a.Remote, ":")
	bn, bp, bok := strings.Cut(b.Remote, ":")
	if !aok || !bok || an != bn || !strings.EqualFold(ap, bp) {
		return false
	}
	ai, ae := os.Stat(a.RcloneConfig)
	bi, be := os.Stat(b.RcloneConfig)
	return ae == nil && be == nil && ai.Mode().IsRegular() && bi.Mode().IsRegular() && os.SameFile(ai, bi)
}

func pushBatch(ctx context.Context, b BatchConfig, configs []Config, transports []transport) (BatchResult, error) {
	return pushBatchWithSpace(ctx, b, configs, transports, availableBytes)
}

func pushBatchWithSpace(ctx context.Context, b BatchConfig, configs []Config, transports []transport, space func(string) (uint64, error)) (result BatchResult, err error) {
	if space == nil {
		space = availableBytes
	}
	if ctx == nil || ctx.Err() != nil {
		return result, stoppedTransfer(ctx)
	}
	if err := validateBatchConfiguration(b, configs); err != nil {
		return result, err
	}
	b.health = b.health.forBatch(b, configs)
	// One group owns preparation and serial verification. Old independent timer
	// units must be drained before enabling this command; their per-destination
	// locks remain an additional guard, not a global resource reservation.
	if err := privateDir(b.StateDir, true); err != nil {
		return result, err
	}
	lockPath := filepath.Join(b.StateDir, "batch.lock")
	if info, err := os.Lstat(lockPath); err == nil && !info.Mode().IsRegular() {
		return result, failure("offsite_state_invalid")
	}
	f, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return result, failure("offsite_storage_unavailable")
	}
	defer f.Close()
	if err := validateBatchLeaseIdentity(b.PhaseLease, f, configs); err != nil {
		return result, err
	}
	// Preserve immediate refusal for an active batch without holding the lock
	// while waiting on an unrelated storage producer. Reacquire after the wait.
	if lock(f) != nil {
		return result, failure("offsite_busy")
	}
	marker := canonicalBatchWorkspaceOwner(b, configs)
	var stopped time.Time
	if b.PhaseLease != "" {
		stopped, err = interruptedBatch(marker)
		if err != nil {
			return result, err
		}
	}
	if err := unlock(f); err != nil {
		return result, failure("offsite_storage_unavailable")
	}
	ctx, cancel := context.WithTimeout(ctx, 24*time.Hour)
	defer cancel()
	starved := b.PhaseLease != "" && starvedByDeploys(configs, stopped)
	if b.PhaseLease != "" && !starved {
		watched, stop, watchErr := backupphase.WatchDeploy(ctx, b.PhaseLease)
		if watchErr != nil {
			return result, failure("offsite_storage_unavailable")
		}
		defer stop()
		ctx = watched
	}
	release, leaseErr := backupphase.Acquire(ctx, b.PhaseLease)
	if leaseErr != nil {
		stop := transferStop(ctx, leaseErr)
		if stop == backupphase.DeployStop && b.PhaseLease != "" {
			// No destination owns this interruption. Record it under the
			// batch lock, which must stay released while waiting for storage.
			if lock(f) != nil {
				return result, failure("offsite_busy")
			}
			if err := rememberInterruption(marker); err != nil {
				return result, err
			}
		}
		if stop != backupphase.NoStop {
			return stoppedBatch(stop, result)
		}
		return result, failure("offsite_storage_unavailable")
	}
	defer release()
	if err := validateBatchLeaseIdentity(b.PhaseLease, f, configs); err != nil {
		return result, err
	}
	if lock(f) != nil {
		return result, failure("offsite_busy")
	}
	// The initial exemption allowed waiting for the phase lease without
	// holding the batch lock. Another batch may have settled the interruption
	// in that window. Recheck under both locks before bypassing deploy requests.
	if starved {
		stopped, err = interruptedBatch(marker)
		if err != nil {
			return result, err
		}
		if !starvedByDeploys(configs, stopped) {
			watched, stop, watchErr := backupphase.WatchDeploy(ctx, b.PhaseLease)
			if watchErr != nil {
				return result, failure("offsite_storage_unavailable")
			}
			defer stop()
			ctx = watched
		}
	}
	durableDestinations := 0
	if b.PhaseLease != "" {
		defer func() {
			var markerErr error
			if durableDestinations == len(configs) {
				// Every destination ledger now carries a terminal attempt,
				// including any durable per-destination deploy cancellation.
				markerErr = clearInterruption(marker)
			} else if result.State == backupphase.CancelledByDeploy || backupphase.ContextStop(ctx) == backupphase.DeployStop {
				// A deployment can leave later destinations unvisited or
				// cancel before an attempt is durably written. Keep the
				// earliest interruption even when an earlier destination
				// completed or failed for a separate reason.
				markerErr = rememberInterruption(marker)
			}
			if err == nil {
				err = markerErr
			}
		}()
	}
	if ctx.Err() != nil {
		return batchCancellation(ctx, result)
	}
	// Legacy batch markers do not bind every destination. Preserve such work
	// for operator inspection instead of authorizing automatic removal.
	if err := reclaimWorkspace(marker.StateDir, binding(marker), legacyBatchPendingOwner(b.Configs, configs[0]), nil); err != nil {
		if stop := transferStop(ctx, err); stop != backupphase.NoStop {
			return stoppedBatch(stop, result)
		}
		return result, err
	}
	if err := checkBatchHeadroom(space, b.StateDir, b.MinFreeBytes, 0); err != nil {
		var ce *core.Error
		if !errors.As(err, &ce) || ce.Code != "offsite_storage_headroom" {
			return result, err
		}
		// A crashed destination may share this volume. Reclaim only owned
		// interrupted work under one destination lock at a time. Busy or
		// unrecognized work stays intact and will be reported when visited.
		var reclaimErr error
		var reclaimIndex int
		for i, c := range configs {
			if ctx.Err() != nil {
				return batchCancellation(ctx, result)
			}
			if err := reclaimInterruptedDestination(ctx, c); err != nil && reclaimErr == nil {
				reclaimErr, reclaimIndex = err, i
			}
		}
		if ctx.Err() != nil {
			return batchCancellation(ctx, result)
		}
		if err := checkBatchHeadroom(space, b.StateDir, b.MinFreeBytes, 0); err != nil {
			return result, batchHeadroomReclaimDiagnostic(err, reclaimIndex, reclaimErr)
		}
	}
	work, err := createWork(marker)
	if err != nil {
		return result, err
	}
	// Keep the destination results; a workspace that could not be emptied
	// keeps its ownership marker so the next run can reclaim it.
	defer func() {
		if cleanup := removeWorkspace(work); cleanup != nil && err == nil {
			err = cleanup
		}
	}()
	shared := &batchPreparation{work: work, floor: b.MinFreeBytes, space: space}
	var failures batchDestinationFailures
	for i, c := range configs {
		if ctx.Err() != nil {
			return failures.cancel(ctx, result)
		}
		var tr transport
		if transports != nil {
			tr = transports[i]
		}
		shared.destination = i
		shared.settled = false
		shared.started = func() { b.health.report(ctx, i) }
		finish := beginBatchPhase(ctx, i, "destination")
		r, e := pushPrepared(ctx, c, tr, shared)
		if shared.settled {
			durableDestinations++
		}
		finish(e)
		b.health.report(ctx, i)
		item := BatchDestinationResult{Index: i, Result: r}
		if shared.deployStop || e == nil && r.State == backupphase.CancelledByDeploy {
			item.Result.State = backupphase.CancelledByDeploy
			result.Destinations = append(result.Destinations, item)
			return failures.cancel(ctx, result)
		}
		if e != nil {
			item.Reason = failures.record(e)
		}
		result.Destinations = append(result.Destinations, item)
		if ctx.Err() != nil {
			// A deploy arriving after the final successful, durably
			// settled destination did not interrupt the batch. Preserve
			// its ordinary aggregate result and clear the marker below.
			if e == nil && durableDestinations == len(configs) && backupphase.ContextStop(ctx) == backupphase.DeployStop {
				break
			}
			return failures.cancel(ctx, result)
		}
	}
	return result, failures.aggregate()
}

// The optional phase lease must be independent of the mutation locks.
func validateBatchLeaseIdentity(phase string, batch *os.File, configs []Config) error {
	if phase == "" {
		return nil
	}
	lease, err := os.Lstat(phase)
	if err != nil {
		return failure("offsite_storage_unavailable")
	}
	batchInfo, err := batch.Stat()
	if err != nil {
		return failure("offsite_storage_unavailable")
	}
	if os.SameFile(lease, batchInfo) {
		return failure("offsite_configuration_invalid")
	}
	for _, c := range configs {
		destination, err := os.Lstat(filepath.Join(c.StateDir, "transfer.lock"))
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			return failure("offsite_storage_unavailable")
		}
		if os.SameFile(lease, destination) {
			return failure("offsite_configuration_invalid")
		}
	}
	return nil
}

// Prospective phase admission, not an atomic reservation against unrelated
// writers. Already allocated shared and pending archives are in available space.
func checkBatchHeadroom(space func(string) (uint64, error), path string, floor, bound int64) error {
	available, err := space(path)
	if err != nil {
		return failure("offsite_storage_unavailable")
	}
	if bound < 0 || bound > 2*maxBundleBytes || available < uint64(floor)+uint64(bound) {
		return failure("offsite_storage_headroom")
	}
	return nil
}

const batchArchivePlacementGuidance = "Offsite batch and destination state directories must support hard links between them. Check that they are on the same filesystem."

// The wrapper retains only the fixed public diagnostic, never the link error.
type batchArchivePlacementError struct{ error }

func (e *batchArchivePlacementError) Unwrap() error { return e.error }

func batchArchiveLinkFailure(err error) error {
	if crossDeviceLink(err) {
		return &batchArchivePlacementError{core.Fail("offsite_storage_unavailable", batchArchivePlacementGuidance, 503)}
	}
	return failure("offsite_storage_unavailable")
}

type batchDestinationFailures struct {
	failed, archivePlacement bool
}

func (f *batchDestinationFailures) record(err error) string {
	f.failed = true
	var placement *batchArchivePlacementError
	if errors.As(err, &placement) {
		f.archivePlacement = true
	}
	var diagnostic *core.Error
	if errors.As(err, &diagnostic) {
		return diagnostic.Code
	}
	return "offsite_failed"
}

func (f batchDestinationFailures) aggregate() error {
	if !f.failed {
		return nil
	}
	if f.archivePlacement {
		return core.Fail("offsite_batch_failed", "At least one destination could not prepare its archive. "+batchArchivePlacementGuidance+" Inspect the local batch status before retrying.", 503)
	}
	return failure("offsite_batch_failed")
}

func batchHeadroomReclaimDiagnostic(headroomErr error, index int, reclaimErr error) error {
	var headroom *core.Error
	if reclaimErr == nil || !errors.As(headroomErr, &headroom) || headroom.Code != "offsite_storage_headroom" {
		return headroomErr
	}
	reason := "offsite_reclaim_failed"
	var reclaim *core.Error
	if errors.As(reclaimErr, &reclaim) && reclaim.Code == "offsite_busy" {
		reason = "offsite_busy"
	}
	return core.Fail("offsite_storage_headroom", fmt.Sprintf(
		"The offsite backup remains below the storage floor. Reclaim for destination index %d could not complete (%s); no transfer started.", index, reason), 503)
}

func (f batchDestinationFailures) cancel(ctx context.Context, result BatchResult) (BatchResult, error) {
	// Only a deploy stop maps to success. An earlier failure blocks
	// that conversion. Ordinary cancellation remains an error, with
	// each destination's failure still recorded in the result.
	stop := backupphase.ContextStop(ctx)
	if f.failed && stop == backupphase.DeployStop {
		return result, f.aggregate()
	}
	return stoppedBatch(stop, result)
}

func batchCancellation(ctx context.Context, result BatchResult) (BatchResult, error) {
	return stoppedBatch(backupphase.ContextStop(ctx), result)
}
func stoppedBatch(stop backupphase.Stop, result BatchResult) (BatchResult, error) {
	if stop == backupphase.DeployStop {
		result.State = backupphase.CancelledByDeploy
		return result, nil
	}
	return result, stop.With(failure("offsite_cancelled"))
}

const offsiteStarvationBound = 2 * time.Hour

var batchNow = time.Now

// An interruption before all destinations durably settle must not overwrite
// any destination's success, failure, or pending transfer. Bind it to this
// destination set.
func interruptionPath(marker Config) string {
	return filepath.Join(marker.StateDir, "interrupted-"+binding(marker)+".json")
}

func interruptedBatch(marker Config) (time.Time, error) {
	path := interruptionPath(marker)
	if _, err := os.Lstat(path); errors.Is(err, os.ErrNotExist) {
		return time.Time{}, nil
	}
	b, err := privateRead(path, 128)
	if err != nil {
		return time.Time{}, err
	}
	var stopped time.Time
	if json.Unmarshal(b, &stopped) != nil || stopped.IsZero() {
		return time.Time{}, failure("offsite_state_invalid")
	}
	return stopped, nil
}

func rememberInterruption(marker Config) error {
	if stopped, err := interruptedBatch(marker); err != nil || !stopped.IsZero() {
		return err
	}
	return writeJSON(interruptionPath(marker), batchNow().UTC())
}

// The caller holds the batch lock. Re-read the marker because another batch
// may have recorded an interruption while this one was waiting for the lease.
func clearInterruption(marker Config) error {
	if stopped, err := interruptedBatch(marker); err != nil || stopped.IsZero() {
		return err
	}
	if err := os.Remove(interruptionPath(marker)); errors.Is(err, os.ErrNotExist) {
		return nil
	} else if err != nil {
		return failure("offsite_storage_unavailable")
	}
	return syncDir(marker.StateDir)
}

func starvedByDeploys(configs []Config, stopped time.Time) bool {
	for _, c := range configs {
		state, err := readState(c)
		if err != nil {
			continue
		}
		if !stopped.IsZero() {
			since := stopped
			if state.LastSuccess != nil {
				since, err = time.Parse(time.RFC3339Nano, state.LastSuccess.SnapshotFinishedAt)
			}
			if err == nil && batchNow().Sub(since) > offsiteStarvationBound {
				return true
			}
		}
		if state.LastAttempt == nil || state.LastAttempt.State != backupphase.CancelledByDeploy {
			continue
		}
		attempt := state.LastAttempt
		finished, err := time.Parse(time.RFC3339Nano, attempt.FinishedAt)
		if err != nil || finished.IsZero() || attempt.FinishedAt != finished.UTC().Format(time.RFC3339Nano) || attempt.Reason != "" {
			continue
		}
		if state.LastSuccess == nil {
			return true
		}
		copied, err := time.Parse(time.RFC3339Nano, state.LastSuccess.SnapshotFinishedAt)
		if err != nil || batchNow().Sub(copied) > offsiteStarvationBound {
			return true
		}
	}
	return false
}
