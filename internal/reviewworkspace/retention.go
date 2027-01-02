package reviewworkspace

import (
	"context"
	"errors"
	"io"
	"maps"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"time"
)

// Prune removes only journal-authorized terminal attempt trees, in bounded
// batches. Renaming before deletion makes interrupted cleanup resumable without
// a second persistence model. os.Root confines even nested symlinks to this root.
// Shared Git caches and durable provider captures are outside this directory.
// A direct pass cannot overlap the scheduled owner or another direct pass.
func (m *Manager) Prune(ctx context.Context, disposable func(context.Context, string) (bool, error)) (int, error) {
	if m == nil || ctx == nil || disposable == nil || !m.pruning.CompareAndSwap(false, true) {
		return 0, errConfiguration
	}
	defer m.pruning.Store(false)
	return m.prune(ctx, disposable)
}

// prune is called only by the current pruning owner.
func (m *Manager) prune(ctx context.Context, disposable func(context.Context, string) (bool, error)) (int, error) {
	return m.pruneWithRename(ctx, disposable, (*os.Root).Rename)
}

func (m *Manager) pruneWithRename(ctx context.Context, disposable func(context.Context, string) (bool, error), rename func(*os.Root, string, string) error) (int, error) {
	removed, local, fatal := m.pruneSweepWithRename(ctx, disposable, rename)
	if fatal != nil {
		return removed, fatal
	}
	if local != nil {
		return removed, local
	}
	return removed, nil
}

// checkoutRefusal is produced only after a verified local refusal to rename or
// remove one checkout. A
// separate result slot keeps errors returned by callbacks fatal, even if they
// return a previously reported local refusal.
type checkoutRefusal struct{ cause error }

func (e *checkoutRefusal) Error() string { return "terminal checkout cleanup refused" }
func (e *checkoutRefusal) Unwrap() error { return e.cause }

func (m *Manager) pruneSweepWithRename(ctx context.Context, disposable func(context.Context, string) (bool, error), rename func(*os.Root, string, string) error) (int, *checkoutRefusal, error) {
	var scan pruneScanSession
	defer scan.close()
	return m.pruneSweepWithScan(ctx, disposable, rename, &scan)
}

// A scan session is private to one pruning owner. Direct passes discard it;
// the scheduled loop may continue a bounded page on its next pass.
func (m *Manager) pruneSweepWithScan(ctx context.Context, disposable func(context.Context, string) (bool, error), rename func(*os.Root, string, string) error, scan *pruneScanSession) (removed int, localRefusal *checkoutRefusal, fatal error) {
	// A record-local eligibility error does not authorize cleanup of that
	// record or maintenance of its cache. Retain a representative error
	// across bounded pages, without resetting the independent scan position.
	recordErr := scan.eligibilityRecordErr
	defer func() {
		fatal = scan.finishPassReport(ctx, fatal, recordErr)
	}()
	root, err := m.openOwnedCheckoutRoot()
	if err != nil {
		return 0, nil, err
	}
	defer root.Close()
	if err := scan.verifyRoot(root); err != nil {
		return 0, nil, err
	}
	refusals, recordErrors := 0, 0
	earlier := maps.Clone(m.refused)
	// refuse reports whether this sweep met its limit of refused checkouts.
	refuse := func(id string, err error) bool {
		if m.refused == nil {
			m.refused = make(map[string]bool)
		}
		m.refused[id] = true
		if localRefusal == nil {
			localRefusal = &checkoutRefusal{cause: err}
		}
		refusals++
		return refusals == 16
	}
	// Resume partially removed trees before admitting new cleanup. The
	// same logical sweep can span bounded scheduled passes; a newly retired
	// tree with incomplete removal forces the next pass back to this phase.
	for scan.phase < 2 {
		if err := scan.openPhase(root); err != nil {
			return removed, nil, err
		}
		resuming := scan.phase == 0
		for {
			entry, readErr := scan.cursor.peek(ctx)
			if errors.Is(readErr, io.EOF) {
				scan.nextPhase()
				break
			}
			if readErr != nil {
				return removed, nil, readErr
			}
			name := entry.Name()
			if strings.HasPrefix(name, ".retired-") != resuming {
				scan.cursor.advance()
				continue
			}
			id := strings.TrimPrefix(name, ".retired-")
			if !strings.HasPrefix(id, "review_attempt_") || !lowerHex(strings.TrimPrefix(id, "review_attempt_"), 32) || !entry.IsDir() || entry.Type()&os.ModeSymlink != 0 {
				scan.cursor.advance()
				continue
			}
			// Refused before a sweep that stopped early: let the others go first.
			if earlier[id] {
				scan.cursor.advance()
				continue
			}
			allowed, err := disposable(ctx, id)
			if err != nil {
				if stop := ctx.Err(); stop != nil && errors.Is(err, stop) {
					scan.cursor.interruptEligibility()
					return removed, nil, err
				}
				if !scan.advanceRecordError(ctx, err) {
					return removed, nil, err
				}
				recordErr = scan.eligibilityRecordErr
				recordErrors++
				if recordErrors == 16 {
					return removed, localRefusal, nil
				}
				continue
			}
			scan.cursor.advanceCompletedNegative(allowed)
			if err := ctx.Err(); err != nil {
				if allowed {
					scan.cursor.interruptEligibility()
				}
				return removed, nil, err
			}
			if !allowed {
				continue
			}
			before, err := root.Lstat(name)
			if err != nil || !before.IsDir() || before.Mode()&os.ModeSymlink != 0 {
				return removed, nil, errVerification
			}
			retired := ".retired-" + id
			renamed := name != retired
			if renamed {
				if _, err := root.Lstat(retired); !errors.Is(err, os.ErrNotExist) {
					return removed, nil, errConflict
				}
				if err := rename(root, name, retired); err != nil {
					if ctx.Err() != nil {
						scan.restartRetired = true
						return removed, nil, ctx.Err()
					}
					if !unchangedRenameRefusal(root, name, retired, before, err) {
						return removed, nil, err
					}
					scan.cursor.advance()
					if refuse(id, err) {
						return removed, localRefusal, nil
					}
					continue
				}
			}
			after, err := root.Lstat(retired)
			if err != nil || !os.SameFile(before, after) {
				return removed, nil, errVerification
			}
			if err := removeRetiredTree(ctx, root, retired, after); err != nil {
				// Re-enter the retired phase before resuming new work if
				// this pass left a newly retired checkout behind.
				if renamed {
					scan.restartRetired = true
				}
				// Retired trees come first in every sweep, so one that cannot
				// be removed must not keep all the others on the disk.
				if ctx.Err() != nil || !localCheckoutRefusal(runtime.GOOS, err) {
					return removed, nil, err
				}
				scan.cursor.advance()
				if refuse(id, err) {
					return removed, localRefusal, nil
				}
				continue
			}
			scan.cursor.advance()
			removed++
			if removed == 16 {
				return removed, localRefusal, nil
			}
		}
	}
	// Everything had its turn, so the next sweep tries the refused ones again.
	clear(m.refused)
	scan.close()
	return removed, localRefusal, nil
}

// unchangedRenameRefusal leaves a known busy checkout in place without treating
// an ambiguous rename or a storage failure as safe to skip.
func unchangedRenameRefusal(root *os.Root, source, target string, before os.FileInfo, err error) bool {
	if !localCheckoutRefusal(runtime.GOOS, err) {
		return false
	}
	current, statErr := root.Lstat(source)
	if statErr != nil || !current.IsDir() || current.Mode()&os.ModeSymlink != 0 || !os.SameFile(before, current) {
		return false
	}
	_, statErr = root.Lstat(target)
	return errors.Is(statErr, os.ErrNotExist)
}

// localCheckoutRefusal classifies only permission failures and Windows sharing
// violations. Identity checks and unexpected storage failures remain fatal.
func localCheckoutRefusal(platform string, err error) bool {
	const windowsSharingViolation = syscall.Errno(32)
	return errors.Is(err, os.ErrPermission) || platform == "windows" && errors.Is(err, windowsSharingViolation)
}

func removeRetiredTree(ctx context.Context, parent *os.Root, path string, retained os.FileInfo) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	root, err := parent.OpenRoot(path)
	if err != nil {
		return err
	}
	defer root.Close()
	opened, err := root.Stat(".")
	if err != nil || !os.SameFile(retained, opened) {
		return errVerification
	}
	if err := removeRetiredChildren(ctx, root, "."); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	latest, err := parent.Lstat(path)
	if err != nil || !os.SameFile(retained, latest) {
		return errVerification
	}
	return parent.Remove(path)
}

// Reopen a bounded page after removing its entries; close each stream before
// descending. All paths stay relative to the pinned retired checkout so the
// number of open descriptors does not grow with its directory depth.
func removeRetiredChildren(ctx context.Context, root *os.Root, path string) error {
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		dir, err := root.Open(path)
		if err != nil {
			return err
		}
		entries, readErr := dir.ReadDir(128)
		closeErr := dir.Close()
		if readErr != nil && !errors.Is(readErr, io.EOF) {
			return readErr
		}
		if closeErr != nil {
			return closeErr
		}
		for _, entry := range entries {
			if err := ctx.Err(); err != nil {
				return err
			}
			child := filepath.Join(path, entry.Name())
			info, err := root.Lstat(child)
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			if err != nil {
				return err
			}
			if info.IsDir() {
				if err := removeRetiredChildren(ctx, root, child); err != nil {
					return err
				}
			}
			// Unlink a symlink entry itself, never its target.
			if err := ctx.Err(); err != nil {
				return err
			}
			if err := root.Remove(child); err != nil && !errors.Is(err, os.ErrNotExist) {
				return err
			}
		}
		if errors.Is(readErr, io.EOF) {
			return nil
		}
	}
}

// runPrunePass returns the error to report and whether independent cache
// maintenance may proceed. The explicit outcome preserves sweep provenance;
// an error returned by the eligibility callback is never a local refusal.
func (m *Manager) runPrunePass(pass context.Context, disposable func(context.Context, string) (bool, error), maintenance func(context.Context) error, rename func(*os.Root, string, string) error) (error, bool) {
	var scan pruneScanSession
	defer scan.close()
	return m.runPrunePassWithScan(pass, disposable, maintenance, rename, &scan)
}

func (m *Manager) runPrunePassWithScan(pass context.Context, disposable func(context.Context, string) (bool, error), maintenance func(context.Context) error, rename func(*os.Root, string, string) error, scan *pruneScanSession) (error, bool) {
	_, local, fatal := m.pruneSweepWithScan(pass, disposable, rename, scan)
	if fatal != nil {
		return fatal, false
	}
	var maintenanceErr error
	if pass.Err() == nil && maintenance != nil {
		maintenanceErr = maintenance(pass)
	}
	cacheAllowed := pass.Err() == nil && maintenanceErr == nil
	if local == nil {
		return maintenanceErr, cacheAllowed
	}
	if maintenanceErr == nil {
		return local, cacheAllowed
	}
	return errors.Join(local, maintenanceErr), false
}

// StartPruning owns one maintenance loop independent of review result polling.
func (m *Manager) StartPruning(ctx context.Context, disposable func(context.Context, string) (bool, error), report func(error)) (<-chan error, error) {
	return m.StartPruningWithMaintenance(ctx, disposable, report, nil)
}

// StartPruningWithMaintenance optionally runs a cooperating local maintenance
// callback after a successful prune or proven checkout-local refusals.
// It shares the same pass deadline, worker
// exclusion, cadence and shutdown context; it creates no second scheduler.
// The callback owns its separate eligibility/custody rules and must obey ctx.
// A nil callback preserves the ordinary checkout-only behavior.
func (m *Manager) StartPruningWithMaintenance(ctx context.Context, disposable func(context.Context, string) (bool, error), report func(error), maintenance func(context.Context) error) (<-chan error, error) {
	if m == nil || ctx == nil || disposable == nil || !m.pruning.CompareAndSwap(false, true) {
		return nil, errConfiguration
	}
	done := make(chan error, 1)
	go func() {
		defer close(done)
		defer m.pruning.Store(false)
		var cachesChecked time.Time
		var scan pruneScanSession
		defer scan.close()
		for ctx.Err() == nil {
			pass, cancel := context.WithTimeout(ctx, 20*time.Second)
			err, cacheAllowed := m.runPrunePassWithScan(pass, disposable, maintenance, (*os.Root).Rename, &scan)
			cancel()
			// Cache repacks get their own budget and run at most hourly. A check
			// that met live work is repeated on the next pass, so a busy day
			// cannot keep missing the quiet minutes.
			// A checkout that cannot be removed says nothing about the caches.
			if now := time.Now(); cacheAllowed && ctx.Err() == nil && now.Sub(cachesChecked) >= cacheCheckInterval {
				span, cancelSpan := context.WithTimeout(ctx, cacheMaintenanceSpan)
				_, cacheErr := m.MaintainCaches(span, now)
				cancelSpan()
				if !errors.Is(cacheErr, errCachesBusy) {
					cachesChecked = now
					if cacheErr != nil {
						err = errors.Join(err, cacheErr)
					}
				}
			}
			if err != nil && ctx.Err() == nil && report != nil {
				report(err)
			}
			timer := time.NewTimer(time.Minute)
			select {
			case <-ctx.Done():
				timer.Stop()
			case <-timer.C:
			}
		}
		done <- nil
	}()
	return done, nil
}
