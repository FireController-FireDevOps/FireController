package reviewworkspace

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// Fetches run with gc.auto=0, and every fetch of new pins adds a pack, so a
// cache grows for ever unless something repacks it. Cache maintenance repacks
// an idle cache into one pack; unreachable objects older than
// cacheUnreachableExpiry are dropped, newer ones stay loose until they expire.
const (
	cacheMaintenancePacks  = 20
	cacheIdle              = 10 * time.Minute
	cacheCheckInterval     = time.Hour
	cacheUnreachableExpiry = "2.days.ago"
	cacheMaintenanceSpan   = 10 * time.Minute
)

var errCachesBusy = errors.New("review caches are in use")

// Only failures confined to one cache may leave other caches eligible.
type cacheLocalMaintenanceError struct{ error }

func (e *cacheLocalMaintenanceError) Unwrap() error { return e.error }

// MaintainCaches repacks each idle bare cache with more than
// cacheMaintenancePacks packs. A cache is idle when its pins have not moved for
// cacheIdle. Workspaces borrow cache objects through --shared, so while any
// exists the repack keeps unreachable objects too; one review left in doubt
// would otherwise stop every repack. The fetch gate is held for one cache at a
// time: no fetch or new pin can interleave with its repack, and a waiting fetch
// gets its turn before the next one. It returns the caches repacked, and
// errCachesBusy when a fetch is running or a due cache is not yet idle and
// there is no other failure. Independent cache-local failures are collected;
// cancellation and failures shared across caches stop the pass.
func (m *Manager) MaintainCaches(ctx context.Context, now time.Time) (int, error) {
	if m == nil || ctx == nil || m.layout() != nil {
		return 0, errConfiguration
	}
	entries, err := os.ReadDir(filepath.Join(m.root, "repositories"))
	if err != nil {
		return 0, err
	}
	return maintainCachesInOrder(ctx, len(entries), func(index int) (bool, error) {
		entry := entries[index]
		name := entry.Name()
		if !entry.IsDir() || entry.Type()&os.ModeSymlink != 0 || !strings.HasSuffix(name, ".git") {
			return false, nil
		}
		cache := filepath.Join(m.root, "repositories", name)
		if privateDirectory(cache, false) != nil {
			return false, nil
		}
		repositoryID, parseErr := strconv.ParseInt(strings.TrimSuffix(name, ".git"), 10, 64)
		if parseErr != nil || repositoryID <= 0 || name != strconv.FormatInt(repositoryID, 10)+".git" {
			return false, nil
		}
		return m.maintainCache(ctx, repositoryID, cache, now)
	})
}

// The visit validates and handles only its own cache. A shared failure or
// cancellation remains terminal; a retained hold never becomes a success.
func maintainCachesInOrder(ctx context.Context, count int, visit func(int) (bool, error)) (int, error) {
	repacked, waiting, held := 0, false, false
	var localErr error
	failures := func() error {
		if held {
			return errors.Join(localErr, errCacheWriterUnproven)
		}
		return localErr
	}
	for index := 0; index < count; index++ {
		if err := ctx.Err(); err != nil {
			return repacked, errors.Join(failures(), err)
		}
		done, err := visit(index)
		switch {
		case errors.Is(err, errCacheWriterUnproven):
			held = true
		case errors.Is(err, errCachesBusy):
			waiting = true
		case err != nil:
			var local *cacheLocalMaintenanceError
			if !errors.As(err, &local) || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
				return repacked, errors.Join(failures(), err)
			}
			localErr = errors.Join(localErr, err)
		case done:
			repacked++
		}
	}
	if err := ctx.Err(); err != nil {
		return repacked, errors.Join(failures(), err)
	}
	if err := failures(); err != nil {
		return repacked, err
	}
	if waiting {
		return repacked, errCachesBusy
	}
	return repacked, nil
}

// A fetch can interrupt a long repack. Keep the gate until Git and its
// children have stopped, then let the scheduler retry at the next idle pass.
func (m *Manager) maintainCache(ctx context.Context, repositoryID int64, cache string, now time.Time) (done bool, err error) {
	m.cacheMu.Lock()
	if m.fetchers != 0 {
		m.cacheMu.Unlock()
		return false, errCachesBusy
	}
	select {
	case m.fetchGate <- struct{}{}:
	default:
		m.cacheMu.Unlock()
		return false, errCachesBusy
	}
	ctx, cancel := context.WithCancelCause(ctx)
	m.stopMaintenance = cancel
	m.cacheMu.Unlock()
	defer func() {
		m.cacheMu.Lock()
		m.stopMaintenance = nil
		<-m.fetchGate
		m.cacheMu.Unlock()
		cancel(nil)
		if !errors.Is(err, errCacheWriterUnproven) && errors.Is(context.Cause(ctx), errCachesBusy) && errors.Is(err, context.Canceled) {
			err = errCachesBusy
		}
	}()
	if err := m.requireCacheWriterAvailable(repositoryID); err != nil {
		return false, err
	}
	qualified, err := m.readCacheWriterBaseline(repositoryID)
	if err != nil || !qualified {
		return false, errCacheWriterUnproven
	}
	due, err := cacheMaintenanceDue(cache, now)
	if err != nil {
		return false, &cacheLocalMaintenanceError{err}
	}
	if !due {
		return false, nil
	}
	borrowed, err := m.workspacesPresent()
	if err != nil {
		return false, err
	}
	// -A loosens recently unreachable objects instead of dropping them, and
	// prune then removes only loose unreachable objects past the expiry.
	// With -k it keeps them all in the new pack. A Git process reading from a
	// replaced pack looks its object up again.
	// One pack thread: delta reuse makes extra threads no faster (live
	// FireMUD cache, ~12 s, ~300 MB peak either way), and Git would
	// otherwise start one per host CPU against the pod's CPU limit.
	unreachable := []string{"-A", "--unpack-unreachable=" + cacheUnreachableExpiry}
	if borrowed {
		unreachable = []string{"-a", "-k"}
	}
	before := snapshotPackArtifacts(cache)
	if _, err, receipt := m.withCacheWriterHold(repositoryID, func() (string, error, fetchProcessReceipt) {
		return m.outputWithReceipt(ctx, cache, append([]string{"--git-dir=" + cache, "-c", "pack.threads=1", "repack", "-d", "-q"}, unreachable...)...)
	}); err != nil {
		removeNewPackArtifacts(before, receipt, isRepackTemporary)
		return false, &cacheLocalMaintenanceError{err}
	}
	if !borrowed {
		if _, err, _ := m.withCacheWriterHold(repositoryID, func() (string, error, fetchProcessReceipt) {
			return m.outputWithReceipt(ctx, cache, "--git-dir="+cache, "prune", "--expire="+cacheUnreachableExpiry)
		}); err != nil {
			return false, &cacheLocalMaintenanceError{err}
		}
	}
	return true, nil
}

func (m *Manager) workspacesPresent() (bool, error) {
	entries, err := os.ReadDir(filepath.Join(m.root, "workspaces"))
	if err != nil {
		return false, err
	}
	if len(entries) > 0 {
		return true, nil
	}
	// Restacks also borrow objects through alternates, outside workspaces.
	entries, err = os.ReadDir(m.root)
	if err != nil {
		return false, err
	}
	for _, entry := range entries {
		if entry.IsDir() && strings.HasPrefix(entry.Name(), ".restack-") {
			return true, nil
		}
	}
	return false, nil
}

func cacheMaintenanceDue(cache string, now time.Time) (bool, error) {
	entries, err := os.ReadDir(filepath.Join(cache, "objects", "pack"))
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	packs := 0
	for _, entry := range entries {
		if strings.HasSuffix(entry.Name(), ".pack") {
			packs++
		}
	}
	if packs <= cacheMaintenancePacks {
		return false, nil
	}
	for _, ref := range []string{"candidate", "base"} {
		info, err := os.Lstat(filepath.Join(cache, "refs", "firecontroller", "cache", ref))
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return false, err
		}
		if now.Sub(info.ModTime()) < cacheIdle {
			return false, errCachesBusy
		}
	}
	return true, nil
}
