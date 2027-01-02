package offsite

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/backup"
	"github.com/FireController-FireDevOps/FireController/internal/backuphealth"
	"github.com/FireController-FireDevOps/FireController/internal/backupphase"
	"github.com/FireController-FireDevOps/FireController/internal/core"
	"github.com/FireController-FireDevOps/FireController/internal/strictjson"
)

type Result struct {
	State            string `json:"state"`
	BackupID         string `json:"backup_id"`
	SourceInstanceID string `json:"source_instance_id"`
	Retained         int    `json:"retained"`
}

type session struct {
	c         Config
	state     Status
	transport transport
	lockFile  *os.File
	work      string
	batch     *batchPreparation
	// A push can prune both before and after upload. Leave ambiguous
	// copies alone until the next push, even if a second read would work.
	skippedExpired map[string]bool
}

func openSession(c Config, t transport) (*session, error) {
	return openSessionWithAdmission(context.Background(), c, t, nil)
}

func lockSession(c Config) (*session, error) {
	if err := privateDir(c.StateDir, true); err != nil {
		return nil, err
	}
	lockPath := filepath.Join(c.StateDir, "transfer.lock")
	if info, err := os.Lstat(lockPath); err == nil && !info.Mode().IsRegular() {
		return nil, failure("offsite_state_invalid")
	}
	f, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, failure("offsite_storage_unavailable")
	}
	if lock(f) != nil {
		f.Close()
		return nil, failure("offsite_busy")
	}
	return &session{c: c, lockFile: f}, nil
}

// Inspect only a destination with existing interruption artifacts. The
// destination lock serializes the check of ledger custody and workspace ownership.
func reclaimInterruptedDestination(ctx context.Context, c Config) error {
	found := false
	for _, name := range []string{"work", "prepare.tar.gz", "pending.tar.gz"} {
		if _, err := os.Lstat(filepath.Join(c.StateDir, name)); err == nil {
			found = true
		} else if !errors.Is(err, os.ErrNotExist) {
			return failure("offsite_storage_unavailable")
		}
	}
	if !found {
		return nil
	}
	s, err := lockSession(c)
	if err != nil {
		return err
	}
	defer s.close()
	s.state, err = readState(c)
	if err != nil {
		return err
	}
	if err = reclaimWork(c); err != nil {
		return err
	}
	if err = s.reclaimUncommittedPreparation(); err != nil {
		return err
	}
	return s.reclaimCompletedSpool(ctx)
}

// Use one open, validated archive and recheck its directory entry before
// removing it. Call only after reading the ledger under the destination lock.
func (s *session) reclaimCompletedSpool(ctx context.Context) error {
	if s.state.Pending != nil {
		return nil
	}
	path := filepath.Join(s.c.StateDir, "pending.tar.gz")
	if _, err := os.Lstat(path); errors.Is(err, os.ErrNotExist) {
		return nil
	} else if err != nil {
		return failure("offsite_storage_unavailable")
	}
	if s.state.LastSuccess == nil {
		return failure("offsite_state_invalid")
	}
	last := *s.state.LastSuccess
	if ctx.Err() != nil {
		return stoppedTransfer(ctx)
	}
	// This only removes an exact already-published local spool. Lowering the
	// transfer cap must not orphan it or permit reading beyond the old receipt.
	file, hash, size, err := openHashedArchive(ctx, path, last.ArchiveBytes)
	if err != nil {
		return transferFailure(ctx, err, "offsite_state_invalid")
	}
	info, statErr := file.Stat()
	closeErr := file.Close()
	if statErr != nil || closeErr != nil || hash != last.ArchiveSHA256 || size != last.ArchiveBytes {
		return failure("offsite_state_invalid")
	}
	current, err := os.Lstat(path)
	if err != nil || !os.SameFile(info, current) || current.Size() != size || !current.ModTime().Equal(info.ModTime()) {
		return failure("offsite_state_invalid")
	}
	if ctx.Err() != nil {
		return stoppedTransfer(ctx)
	}
	if os.Remove(path) != nil || syncDir(s.c.StateDir) != nil {
		return failure("offsite_storage_unavailable")
	}
	return nil
}

// A persisted attempt precedes creation of this reserved path; pending intent
// can own it until the spool rename. Absent or invalid ledger state never
// establishes custody for pressure-driven removal.
func (s *session) reclaimUncommittedPreparation() error {
	if s.state.Pending != nil {
		return nil
	}
	prepared := filepath.Join(s.c.StateDir, "prepare.tar.gz")
	info, err := os.Lstat(prepared)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return failure("offsite_storage_unavailable")
	}
	if s.state.LastAttempt == nil || !info.Mode().IsRegular() || runtime.GOOS != "windows" && info.Mode().Perm()&0077 != 0 {
		return failure("offsite_state_invalid")
	}
	if os.Remove(prepared) != nil || syncDir(s.c.StateDir) != nil {
		return failure("offsite_storage_unavailable")
	}
	return nil
}

func openSessionWithAdmission(ctx context.Context, c Config, t transport, admit func() error) (*session, error) {
	s, err := lockSession(c)
	if err != nil {
		return nil, err
	}
	s.state, err = readState(c)
	if err != nil {
		s.close()
		return nil, err
	}
	if err = reclaimWork(c); err != nil {
		s.close()
		return nil, err
	}
	if admit != nil {
		if err = s.reclaimUncommittedPreparation(); err != nil {
			s.close()
			return nil, err
		}
		// A completed spool still counts against this state directory's
		// space. Clear it before headroom admission, or a destination on its
		// own small volume could be refused forever by its own leftover.
		if err = s.reclaimCompletedSpool(ctx); err != nil {
			s.close()
			return nil, err
		}
		if err = admit(); err != nil {
			s.close()
			return nil, err
		}
	}
	s.work, err = createWork(c)
	if err != nil {
		s.close()
		return nil, err
	}
	if t == nil {
		t, err = newTransport(c, s.work)
	}
	if err != nil {
		s.close()
		return nil, err
	}
	if r, ok := t.(*rclone); ok {
		r.custody = s.lockFile
	}
	s.transport = t
	return s, nil
}

// A single reserved workspace bounds disk use across hard kills. Reclaim only
// this connection's published marker or its narrowly recognized creation remnant.
func prepareWork(c Config) (string, error) {
	if err := reclaimWork(c); err != nil {
		return "", err
	}
	return createWork(c)
}

func reclaimWork(c Config) error {
	return reclaimWorkspace(c.StateDir, binding(c), "", nil)
}

// A complete legacy owner may be checked by the batch caller. An incomplete
// marker never uses that wider proof and still permits only an empty directory.
func reclaimWorkspace(state, owner, legacyPending string, legacyComplete func(string) bool) error {
	dir := filepath.Join(state, "work")
	if _, err := os.Lstat(dir); err == nil {
		if err = privateDir(dir, false); err != nil {
			return err
		}
		marker := filepath.Join(dir, ".owner")
		if _, err := os.Lstat(marker); errors.Is(err, os.ErrNotExist) {
			if err := removeUnpublishedMarkerWork(dir, owner, legacyPending); err != nil {
				return err
			}
		} else {
			b, err := privateRead(marker, 128)
			if err != nil || string(b) != owner && (legacyComplete == nil || !legacyComplete(string(b))) {
				return failure("offsite_state_invalid")
			}
			if removeWorkspace(dir) != nil {
				return failure("offsite_storage_unavailable")
			}
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return failure("offsite_storage_unavailable")
	}
	return nil
}

func createWork(c Config) (string, error) {
	dir := filepath.Join(c.StateDir, "work")
	if os.Mkdir(dir, 0700) != nil {
		return "", failure("offsite_storage_unavailable")
	}
	marker := filepath.Join(dir, ".owner")
	pending := filepath.Join(dir, ".owner.pending")
	f, err := os.OpenFile(pending, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return "", failure("offsite_storage_unavailable")
	}
	_, writeErr := f.Write([]byte(binding(c)))
	syncErr := f.Sync()
	closeErr := f.Close()
	if writeErr != nil || syncErr != nil || closeErr != nil {
		return "", failure("offsite_storage_unavailable")
	}
	// Publish only the synced complete binding, without replacing any marker.
	if os.Link(pending, marker) != nil || os.Remove(pending) != nil || syncDir(dir) != nil {
		return "", failure("offsite_storage_unavailable")
	}
	return dir, nil
}

// removeWorkspace empties an owned workspace before removing its ownership
// marker. os.RemoveAll can delete the marker and then fail on contents it
// cannot remove, leaving a nonempty unowned directory that no later run may
// reclaim; removing the marker last keeps such a failure reclaimable.
func removeWorkspace(dir string) error {
	entries, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return failure("offsite_storage_unavailable")
	}
	for _, entry := range entries {
		if entry.Name() != ".owner" && os.RemoveAll(filepath.Join(dir, entry.Name())) != nil {
			return failure("offsite_storage_unavailable")
		}
	}
	if err = os.Remove(filepath.Join(dir, ".owner")); err != nil && !errors.Is(err, os.ErrNotExist) {
		return failure("offsite_storage_unavailable")
	}
	if os.Remove(dir) != nil {
		return failure("offsite_storage_unavailable")
	}
	return nil
}

func removeUnpublishedMarkerWork(dir, owner string, legacy ...string) error {
	f, err := os.Open(dir)
	if err != nil {
		return failure("offsite_state_invalid")
	}
	entries, err := f.ReadDir(2)
	closeErr := f.Close()
	if err != nil && !errors.Is(err, io.EOF) || closeErr != nil || len(entries) > 1 {
		return failure("offsite_state_invalid")
	}
	if len(entries) == 1 {
		if entries[0].Name() != ".owner.pending" {
			return failure("offsite_state_invalid")
		}
		pending := filepath.Join(dir, ".owner.pending")
		b, err := privateRead(pending, int64(len(owner)))
		matches := strings.HasPrefix(owner, string(b))
		for _, old := range legacy {
			matches = matches || old != "" && strings.HasPrefix(old, string(b))
		}
		if err != nil || !matches {
			return failure("offsite_state_invalid")
		}
		if os.Remove(pending) != nil {
			return failure("offsite_storage_unavailable")
		}
	}
	// Never recursively remove an unpublished directory, even after validating
	// its one reserved temporary marker. Unexpected contents remain untouched.
	if os.Remove(dir) != nil {
		return failure("offsite_state_invalid")
	}
	return nil
}

func (s *session) close() {
	if s.work != "" {
		_ = removeWorkspace(s.work)
	}
	if s.lockFile != nil {
		s.lockFile.Close()
	}
}
func (s *session) save() error {
	return writeJSON(filepath.Join(s.c.StateDir, "offsite.json"), s.state)
}
func (c Config) backupDir(r Receipt) string {
	return c.Remote + "/" + c.InstanceID + "/" + r.ID
}

func (s *session) object(r Receipt, file string) string {
	return s.c.backupDir(r) + "/" + file
}

func (s *session) remoteReceipt(ctx context.Context, r Receipt) (Receipt, error) {
	value, err := s.receiptAt(ctx, s.object(r, "receipt.json"))
	if err == nil && value.ID != r.ID {
		return value, failure("offsite_remote_conflict")
	}
	return value, err
}

func (s *session) receiptAt(ctx context.Context, name string) (Receipt, error) {
	b, err := s.transport.read(ctx, name)
	if err != nil {
		return Receipt{}, err
	}
	var value Receipt
	if len(b) > 4096 || strictjson.Decode(b, &value) != nil || !validReceipt(value, s.c) {
		return value, failure("offsite_remote_conflict")
	}
	return value, nil
}

func (s *session) publishLatest(ctx context.Context, r Receipt) error {
	name := s.c.Remote + "/" + s.c.InstanceID + "/latest.json"
	old, err := s.receiptAt(ctx, name)
	if err != nil && !errors.Is(err, notFound) {
		return err
	}
	if err == nil && old == r {
		return nil
	}
	// Equal sequences retain the same committed history; wall-clock order
	// cannot establish rollback when the source clock has moved backwards.
	if err == nil && old.EventSequence > r.EventSequence {
		return failure("offsite_source_rollback")
	}
	file := filepath.Join(s.work, "latest.json")
	if err = writeJSON(file, r); err != nil {
		return err
	}
	if err = s.transport.put(ctx, file, name); err != nil {
		return err
	}
	actual, err := s.receiptAt(ctx, name)
	if err != nil {
		return err
	}
	if actual != r {
		return failure("offsite_remote_conflict")
	}
	return nil
}

func (s *session) verifyRemote(ctx context.Context, r Receipt) error {
	if err := receiptTransferSize(ctx, r, s.c); err != nil {
		return err
	}
	download := filepath.Join(s.work, "verify.tar.gz")
	if err := s.downloadArchive(ctx, r, download); err != nil {
		return err
	}
	defer os.Remove(download)
	var verifiedArchive *os.File
	if s.batch != nil {
		var err error
		verifiedArchive, err = openReceiptArchive(ctx, download, r, s.c)
		if err != nil {
			return transferFailure(ctx, err, "offsite_archive_invalid")
		}
		defer verifiedArchive.Close()
		if s.batch.verified[r] {
			return nil
		}
	}
	stage, err := os.MkdirTemp(s.work, "verify-")
	if err != nil {
		return failure("offsite_storage_unavailable")
	}
	defer os.RemoveAll(stage)
	if s.batch != nil {
		return s.batch.validateVerifiedArchive(ctx, verifiedArchive, stage, r, s.c)
	}
	_, err = unpack(ctx, download, stage, r, s.c)
	return err
}

const maxSourceRootEntries = 4096
const maxSourceBundles = 1000

// Discovery has separate bounds for root entries and canonical bundle names.
// Hidden publication staging and unrelated files do not consume retention's
// bundle allowance. A matching name alone never establishes backup validity.
func sourceBundleEntries(ctx context.Context, c Config) ([]os.DirEntry, error) {
	if ctx.Err() != nil {
		return nil, stoppedTransfer(ctx)
	}
	if err := privateDir(c.SourceRoot, false); err != nil {
		return nil, err
	}
	f, err := os.Open(c.SourceRoot)
	if err != nil {
		return nil, failure("offsite_source_invalid")
	}
	defer f.Close()
	entries, err := f.ReadDir(maxSourceRootEntries + 1)
	if ctx.Err() != nil {
		return nil, stoppedTransfer(ctx)
	}
	if err != nil && !errors.Is(err, io.EOF) {
		return nil, failure("offsite_source_invalid")
	}
	if len(entries) > maxSourceRootEntries {
		return nil, failure("offsite_source_limit")
	}
	bundles := make([]os.DirEntry, 0, min(len(entries), maxSourceBundles))
	for _, entry := range entries {
		if ctx.Err() != nil {
			return nil, stoppedTransfer(ctx)
		}
		if bundleID.MatchString(entry.Name()) {
			if len(bundles) == maxSourceBundles {
				return nil, failure("offsite_source_limit")
			}
			bundles = append(bundles, entry)
		}
	}
	return bundles, nil
}

func newest(ctx context.Context, c Config) (backup.Summary, error) {
	entries, err := sourceBundleEntries(ctx, c)
	if err != nil {
		return backup.Summary{}, err
	}
	return newestEntries(ctx, c, entries)
}

func newestEntries(ctx context.Context, c Config, entries []os.DirEntry) (backup.Summary, error) {
	selected, err := newestManifest(ctx, c, entries)
	if err != nil {
		return backup.Summary{}, err
	}
	s, err := backup.Inspect(ctx, filepath.Join(c.SourceRoot, selected.ID))
	if err != nil {
		return s, transferFailure(ctx, err, "offsite_source_invalid")
	}
	if s.SourceInstanceID != c.InstanceID {
		return s, failure("offsite_source_invalid")
	}
	return s, nil
}

func newestManifest(ctx context.Context, c Config, entries []os.DirEntry) (backup.Manifest, error) {
	if ctx.Err() != nil {
		return backup.Manifest{}, stoppedTransfer(ctx)
	}
	var selected backup.Manifest
	for _, entry := range entries {
		if ctx.Err() != nil {
			return backup.Manifest{}, stoppedTransfer(ctx)
		}
		if !bundleID.MatchString(entry.Name()) {
			continue
		}
		if !entry.IsDir() || entry.Type()&os.ModeSymlink != 0 {
			return backup.Manifest{}, failure("offsite_source_invalid")
		}
		path := filepath.Join(c.SourceRoot, entry.Name())
		b, err := privateRead(filepath.Join(path, "manifest.json"), 64<<20)
		if err != nil {
			// Local retention can remove an enumerated bundle. An existing
			// candidate with a missing or invalid manifest must still fail.
			if _, statErr := os.Lstat(path); errors.Is(statErr, os.ErrNotExist) {
				continue
			}
			return backup.Manifest{}, failure("offsite_source_invalid")
		}
		var m backup.Manifest
		if strictjson.Decode(b, &m) != nil || m.ID != entry.Name() {
			return backup.Manifest{}, failure("offsite_source_invalid")
		}
		if m.SourceInstanceID != c.InstanceID {
			continue
		}
		at, e := time.Parse(time.RFC3339Nano, m.SnapshotFinishedAt)
		if e != nil {
			return backup.Manifest{}, failure("offsite_source_invalid")
		}
		previous, _ := time.Parse(time.RFC3339Nano, selected.SnapshotFinishedAt)
		if selected.ID == "" || m.EventSequence > selected.EventSequence || m.EventSequence == selected.EventSequence && (at.After(previous) || at.Equal(previous) && m.ID > selected.ID) {
			selected = m
		}
	}
	if ctx.Err() != nil {
		return backup.Manifest{}, stoppedTransfer(ctx)
	}
	if selected.ID == "" {
		return backup.Manifest{}, failure("offsite_source_empty")
	}
	return selected, nil
}

// Push performs one finite operator cycle. A deployment timer owns cadence;
// no serving process, per-agent read or provider review path calls it.
func Push(ctx context.Context, configPath string) (Result, error) {
	c, err := loadConfig(configPath)
	if err != nil {
		return Result{}, err
	}
	result, err := push(ctx, c, nil)
	return result, publicFailure(err)
}

func push(ctx context.Context, c Config, t transport) (Result, error) {
	return pushPrepared(ctx, c, t, nil)
}

func deployInterrupted(ctx context.Context, err error) bool {
	return transferStop(ctx, err) == backupphase.DeployStop
}

// An attempt that has never published a receipt can set aside only its own
// fresh preparation. The reservation can be recovered on either side of the
// ledger write. No remote deletion is implied by cancellation.
func (s *session) discardUnpublishedPreparation() error {
	pending := filepath.Join(s.c.StateDir, "pending.tar.gz")
	prepared := filepath.Join(s.c.StateDir, "prepare.tar.gz")
	if _, err := os.Lstat(pending); err == nil {
		if _, err := os.Lstat(prepared); !errors.Is(err, os.ErrNotExist) {
			return failure("offsite_state_invalid")
		}
		if os.Rename(pending, prepared) != nil || syncDir(s.c.StateDir) != nil {
			return failure("offsite_storage_unavailable")
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return failure("offsite_storage_unavailable")
	}
	receipt := s.state.Pending
	s.state.Pending = nil
	if err := s.save(); err != nil {
		s.state.Pending = receipt
		return err
	}
	return s.reclaimUncommittedPreparation()
}

func (s *session) finishDeployCancellation(discard bool) error {
	if discard {
		if err := s.discardUnpublishedPreparation(); err != nil {
			return err
		}
	}
	if err := removeWorkspace(s.work); err != nil {
		return err
	}
	s.work = ""
	return nil
}

func pushPrepared(ctx context.Context, c Config, t transport, shared *batchPreparation) (result Result, err error) {
	if shared != nil {
		// Record the first cause on the destination context even when
		// admission fails before there is a durable attempt. A subsequent
		// deploy may cancel the parent after this destination timed out.
		defer func() {
			shared.deployStop = !shared.settled && ctx != nil && deployInterrupted(ctx, err)
		}()
	}
	if ctx == nil || ctx.Err() != nil {
		return result, stoppedTransfer(ctx)
	}
	duration, _ := time.ParseDuration(c.Timeout)
	parent := ctx
	transferDeadline := time.Now().Add(duration)
	ctx, cancel := context.WithDeadline(parent, transferDeadline)
	defer func() { cancel() }()
	admit := func() error {
		if shared == nil {
			return nil
		}
		if ctx.Err() != nil {
			return stoppedTransfer(ctx)
		}
		if err := shared.admit(filepath.Dir(shared.work), 0); err != nil {
			return err
		}
		return shared.admit(c.StateDir, 0)
	}
	s, err := openSessionWithAdmission(ctx, c, t, admit)
	if err != nil {
		return result, err
	}
	defer s.close()
	s.batch = shared
	if shared != nil {
		timed := &batchTimedTransport{transport: s.transport}
		s.transport = timed
		defer func() { timed.report(ctx, shared.destination) }()
	}
	s.state.LastAttempt = &Attempt{State: "running", StartedAt: time.Now().UTC().Format(time.RFC3339Nano)}
	if err = s.save(); err != nil {
		return result, err
	}
	if shared != nil && shared.started != nil {
		// The durable running report has its own bounded I/O budget.
		// Stop the destination timer only for that wait, retaining the
		// admission time already spent and the original parent's deadline.
		var remaining time.Duration
		if ctx.Err() == nil {
			cancel()
			// Preserve any stop that won the race with cancel. If detaching
			// used the last of our time, establish the timeout now, before
			// a deploy during the report can become the first cause.
			if context.Cause(ctx) == context.Canceled {
				remaining = time.Until(transferDeadline)
				if remaining <= 0 {
					expired, stop := context.WithDeadline(parent, transferDeadline)
					ctx, cancel = expired, stop
				}
			}
		}
		shared.started()
		if remaining > 0 {
			// The existing defer owns the replacement timer.
			resumed, stop := context.WithTimeout(parent, remaining)
			ctx, cancel = resumed, stop
		}
	}
	discardOnCancel := false
	defer func() {
		if deployInterrupted(ctx, err) {
			err = s.finishDeployCancellation(discardOnCancel)
			if err == nil {
				result.State = backupphase.CancelledByDeploy
				result.SourceInstanceID = c.InstanceID
			}
		}
		s.state.LastAttempt.FinishedAt = time.Now().UTC().Format(time.RFC3339Nano)
		if err != nil {
			err = publicFailure(err)
			s.state.LastAttempt.State = "failed"
			s.state.LastAttempt.Reason = "offsite_failed"
			var e *core.Error
			if errors.As(err, &e) {
				s.state.LastAttempt.Reason = e.Code
			}
		} else {
			s.state.LastAttempt.State = result.State
		}
		if saveErr := s.save(); saveErr != nil {
			err = saveErr
		} else if shared != nil {
			shared.settled = true
		}
	}()
	if shared != nil && shared.started != nil && ctx.Err() != nil {
		return result, stoppedTransfer(ctx)
	}
	archive := filepath.Join(c.StateDir, "pending.tar.gz")
	if s.state.Pending == nil {
		if err := s.reclaimCompletedSpool(ctx); err != nil {
			return result, err
		}
		// Retry cleanup first. A deletion refusal or an exact keeper from an
		// older schema leaves cleanup deferred until a fresh copy is verified.
		var retentionErr error
		if len(expiredCopies(s.state, c)) > 0 {
			retentionErr = s.prune(ctx, false)
			if retentionErr != nil {
				if saveErr := s.save(); saveErr != nil {
					return result, saveErr
				}
				var deletion *retentionDeleteError
				if ctx.Err() != nil {
					return result, retentionErr
				}
				if !errors.As(retentionErr, &deletion) && !errors.Is(retentionErr, backup.ErrSnapshotSchemaOutdated) {
					return result, retentionErr
				}
			}
		}
		var selected backup.Summary
		var schemaMismatch bool
		var e error
		if shared == nil {
			selected, e = newest(ctx, c)
		} else {
			selected, schemaMismatch, e = shared.selectSource(ctx, c)
		}
		if e != nil {
			return result, e
		}
		if schemaMismatch {
			if ctx.Err() != nil {
				return result, stoppedTransfer(ctx)
			}
			result = Result{State: backuphealth.WaitingForBackup, SourceInstanceID: c.InstanceID, Retained: len(s.state.Owned)}
			if s.state.LastSuccess != nil {
				result.BackupID = s.state.LastSuccess.ID
			}
			return result, retentionErr
		}
		for _, r := range s.state.Owned {
			if selected.ID == r.ID {
				// Raising Keep can remove the need for earlier refused cleanup.
				// Clear that warning only after successful source selection;
				// failed or canceled work retains its original diagnostics.
				if len(expiredCopies(s.state, c)) == 0 {
					s.state.RetentionReason = ""
				}
				return Result{State: "unchanged", BackupID: selected.ID, SourceInstanceID: c.InstanceID, Retained: len(s.state.Owned)}, retentionErr
			}
		}
		if s.state.LastSuccess != nil && selected.EventSequence < s.state.LastSuccess.EventSequence {
			return result, failure("offsite_source_rollback")
		}
		if len(s.state.Owned) >= maxOwned {
			return result, failure("offsite_retention_limit")
		}
		// Preparation uses a stable, separately owned path. No remote effect is
		// possible before its receipt and complete archive are durable locally.
		prepared := filepath.Join(c.StateDir, "prepare.tar.gz")
		var r Receipt
		if shared == nil {
			r, e = packVerified(ctx, selected, prepared, c)
		} else {
			r, e = shared.linkArchive(ctx, *shared.selected, prepared, c)
		}
		if e != nil {
			return result, e
		}
		// Inspect the captured archive, not the source again: local retention
		// can remove the original after it was selected.
		if shared == nil {
			check, e := os.MkdirTemp(s.work, "prepared-")
			if e != nil {
				return result, failure("offsite_storage_unavailable")
			}
			_, e = unpack(ctx, prepared, check, r, c)
			cleanupErr := os.RemoveAll(check)
			if e != nil {
				return result, e
			}
			if cleanupErr != nil {
				return result, failure("offsite_storage_unavailable")
			}
		}
		// Persist the intent before moving the complete spool. Recovery can
		// finish either side of that rename without needing the source bundle.
		s.state.Pending = &r
		if err = s.save(); err != nil {
			return result, err
		}
		discardOnCancel = true
	}
	// Persisted pending work also keeps this bound: never publish another
	// receipt that cannot be added to the supported ownership inventory.
	if len(s.state.Owned) >= maxOwned {
		return result, failure("offsite_retention_limit")
	}
	r := *s.state.Pending
	if err := receiptTransferSize(ctx, r, c); err != nil {
		return result, err
	}
	if _, e := os.Lstat(archive); errors.Is(e, os.ErrNotExist) {
		prepared := filepath.Join(c.StateDir, "prepare.tar.gz")
		h, n, e := fileHash(ctx, prepared, c.MaxBundleBytes)
		if e != nil || h != r.ArchiveSHA256 || n != r.ArchiveBytes {
			return result, transferFailure(ctx, e, "offsite_pending_invalid")
		}
		if os.Rename(prepared, archive) != nil || syncDir(c.StateDir) != nil {
			return result, failure("offsite_storage_unavailable")
		}
	}
	h, n, e := fileHash(ctx, archive, c.MaxBundleBytes)
	if e != nil || h != r.ArchiveSHA256 || n != r.ArchiveBytes {
		return result, transferFailure(ctx, e, "offsite_pending_invalid")
	}
	// Pending is persisted only after these exact bytes passed full
	// validation, and they still hash to the receipt. A recovery run in a
	// later batch must not repeat that extraction: it costs about as long as
	// the destination timeout, so one failed read-back would make every later
	// run spend its whole budget re-checking the old copy and never reach the
	// new backup. The remote copy is still downloaded and hashed.
	if s.batch != nil {
		s.batch.markVerified(r)
	}
	remote, e := s.remoteReceipt(ctx, r)
	if e != nil && !errors.Is(e, notFound) {
		return result, e
	}
	if e == nil && remote != r {
		return result, failure("offsite_remote_conflict")
	}
	uploaded := errors.Is(e, notFound)
	// The provider may save the archive before we get its reply. Retry
	// this same publication even if a deploy interrupts the first put.
	discardOnCancel = false
	if uploaded {
		if err = s.transport.put(ctx, archive, s.object(r, "archive.tar.gz")); err != nil {
			return result, err
		}
	}
	// Only an upload made just now is known to have a checksum the provider
	// computed itself; any other remote copy is downloaded again.
	if uploaded && c.Verify == verifyChecksum && r.ArchiveBytes <= maxChecksumBytes {
		err = s.transport.check(ctx, archive, s.object(r, "archive.tar.gz"))
	} else {
		err = s.verifyRemote(ctx, r)
	}
	if err != nil {
		return result, err
	}
	if ctx.Err() != nil {
		return result, stoppedTransfer(ctx)
	}
	if errors.Is(e, notFound) {
		receiptPath := filepath.Join(s.work, "receipt.json")
		if err = writeJSON(receiptPath, r); err != nil {
			return result, err
		}
		if err = s.transport.put(ctx, receiptPath, s.object(r, "receipt.json")); err != nil {
			return result, err
		}
	}
	remote, e = s.remoteReceipt(ctx, r)
	if e != nil || remote != r {
		if e != nil {
			return result, e
		}
		return result, failure("offsite_remote_conflict")
	}
	if err = s.publishLatest(ctx, r); err != nil {
		return result, err
	}
	s.state.LastSuccess = &r
	s.state.Pending = nil
	s.state.Owned = append(s.state.Owned, r)
	if err = s.save(); err != nil {
		return result, err
	}
	if os.Remove(archive) != nil || syncDir(c.StateDir) != nil {
		return result, failure("offsite_storage_unavailable")
	}
	if err = s.prune(ctx, true); err != nil {
		return result, err
	}
	return Result{State: "complete", BackupID: r.ID, SourceInstanceID: c.InstanceID, Retained: len(s.state.Owned)}, nil
}

func (s *session) prune(ctx context.Context, newestVerified bool) (err error) {
	defer func() {
		if deployInterrupted(ctx, err) {
			return
		}
		switch {
		case err != nil:
			s.state.RetentionReason = "offsite_retention_failed"
		case len(s.skippedExpired) != 0:
			s.state.RetentionReason = "offsite_expired_copy_unreadable"
		default:
			s.state.RetentionReason = ""
		}
	}()
	if ctx.Err() != nil {
		return stoppedTransfer(ctx)
	}
	expired := expiredCopies(s.state, s.c)
	if len(expired) == 0 {
		s.state.RetentionReason = ""
		return nil
	}
	if s.state.LastSuccess == nil {
		return failure("offsite_retention_conflict")
	}
	keeper := *s.state.LastSuccess
	found := false
	for _, r := range s.state.Owned {
		if r.EventSequence > keeper.EventSequence {
			return failure("offsite_retention_conflict")
		}
		found = found || r == keeper
	}
	if !found {
		return failure("offsite_retention_conflict")
	}
	s.state.Owned = newestFirst(s.state)
	if !newestVerified {
		r := *s.state.LastSuccess
		actual, e := s.remoteReceipt(ctx, r)
		if e != nil || actual != r {
			return transferFailure(ctx, e, "offsite_retention_conflict")
		}
		if err = s.verifyRemote(ctx, r); err != nil {
			return err
		}
	}
	for _, r := range expired {
		if ctx.Err() != nil {
			return stoppedTransfer(ctx)
		}
		if s.skippedExpired[r.ID] {
			continue
		}
		err = s.removeExpired(ctx, r)
		if err == errExpiredUnreadable {
			if s.skippedExpired == nil {
				s.skippedExpired = make(map[string]bool)
			}
			s.skippedExpired[r.ID] = true
			logger := slog.Default()
			if s.batch != nil {
				logger = logger.With("destination", s.batch.destination)
			}
			logger.WarnContext(ctx, "Kept an expired offsite backup because its receipt or archive could not be verified")
			continue
		}
		if err != nil {
			return err
		}
		s.state.Owned = slices.DeleteFunc(s.state.Owned, func(owned Receipt) bool { return owned == r })
		if err = s.save(); err != nil {
			return err
		}
	}
	return nil
}

var errExpiredUnreadable = errors.New("unreadable expired offsite copy")

// Only provider reads of expired objects can skip a copy. A stopped
// transfer or a failure of local storage or integrity checks stays fatal.
func expiredReadError(ctx context.Context, err error) error {
	if errors.Is(err, notFound) {
		if ctx.Err() != nil {
			return stoppedTransfer(ctx)
		}
		return errExpiredUnreadable
	}
	if cause, ok := err.(*core.Error); ok && ctx.Err() == nil {
		switch cause.Code {
		case "offsite_remote_conflict", "offsite_output_limit", "offsite_transport_failed":
			return errExpiredUnreadable
		}
	}
	return err
}

func (s *session) expiredReceiptCount(ctx context.Context, r Receipt) (int, error) {
	actual, err := s.remoteReceipt(ctx, r)
	if errors.Is(err, notFound) {
		return 0, nil
	}
	if err != nil {
		// Only an expired copy can use the duplicate check. The keeper,
		// publication and restore paths still require a single receipt.
		if cause, ok := err.(*core.Error); ok && cause.Code == "offsite_remote_conflict" && ctx.Err() == nil {
			return s.transport.matchReceipts(ctx, r)
		}
		return 0, err
	}
	if actual != r {
		return 0, failure("offsite_remote_conflict")
	}
	return 1, nil
}

func (s *session) recheckReceipts(ctx context.Context, r Receipt, count int) error {
	n, err := s.transport.matchReceipts(ctx, r)
	if err != nil {
		return expiredReadError(ctx, err)
	}
	if ctx.Err() != nil {
		return stoppedTransfer(ctx)
	}
	if n != count {
		return errExpiredUnreadable
	}
	return nil
}

func (s *session) removeExpired(ctx context.Context, r Receipt) error {
	copies, err := s.expiredReceiptCount(ctx, r)
	if err != nil {
		return expiredReadError(ctx, err)
	}
	if err := receiptTransferSize(ctx, r, s.c); err != nil {
		return err
	}

	// A download by name can choose one of several same-name objects.
	// Require a unique listing before trusting either size or contents.
	archive := s.object(r, "archive.tar.gz")
	n, err := s.transport.size(ctx, archive)
	missingArchive := errors.Is(err, notFound)
	if err != nil && !missingArchive {
		return expiredReadError(ctx, err)
	}
	if ctx.Err() != nil {
		return stoppedTransfer(ctx)
	}
	if copies == 0 {
		if missingArchive {
			return nil // Interrupted after both deletes, before the ledger save.
		}
		return errExpiredUnreadable
	}
	if !missingArchive {
		if n != r.ArchiveBytes {
			return failure("offsite_remote_conflict")
		}
		if s.c.Verify != verifyChecksum {
			if err := s.checkExpiredArchive(ctx, r); err != nil {
				return err
			}
		}
		if ctx.Err() != nil {
			return stoppedTransfer(ctx)
		}
		// A large download can take minutes. Refuse a group that changed
		// while checking the archive, before touching either object.
		if copies > 1 {
			if err := s.recheckReceipts(ctx, r, copies); err != nil {
				return err
			}
		}
		if err := s.transport.remove(ctx, archive); err != nil {
			return retentionDeleteFailure(ctx, err)
		}
	}
	if ctx.Err() != nil {
		return stoppedTransfer(ctx)
	}
	if copies > 1 {
		if err := s.recheckReceipts(ctx, r, copies); err != nil {
			return err
		}
		err = s.transport.removeReceipts(ctx, r, copies)
	} else {
		err = s.transport.remove(ctx, s.object(r, "receipt.json"))
	}
	if err != nil {
		return retentionDeleteFailure(ctx, err)
	}
	return nil
}

func (s *session) checkExpiredArchive(ctx context.Context, r Receipt) error {
	archive := filepath.Join(s.work, "prune.tar.gz")
	if err := s.downloadArchive(ctx, r, archive); err != nil {
		return expiredReadError(ctx, err)
	}
	h, n, err := fileHash(ctx, archive, s.c.MaxBundleBytes)
	os.Remove(archive)
	if err != nil || h != r.ArchiveSHA256 || n != r.ArchiveBytes {
		return transferFailure(ctx, err, "offsite_remote_conflict")
	}
	return nil
}

// Only delete failures use this marker. A skipped copy never grants delete
// authority or relaxes keeper verification on the next push.
type retentionDeleteError struct{ cause error }

func (e *retentionDeleteError) Error() string { return e.cause.Error() }
func (e *retentionDeleteError) Unwrap() error { return e.cause }

func retentionDeleteFailure(ctx context.Context, err error) error {
	if stop := transferStop(ctx, err); stop != backupphase.NoStop {
		return stop.With(failure("offsite_cancelled"))
	}
	var cause *core.Error
	if errors.As(err, &cause) && (cause.Code == "offsite_cancelled" || cause.Code == "offsite_storage_unavailable" || cause.Code == "offsite_state_invalid") {
		return err
	}
	return &retentionDeleteError{cause: err}
}

func Fetch(ctx context.Context, configPath, id, destination string) (backup.Summary, error) {
	if ctx == nil || !ValidFetchTarget(id, destination) {
		return backup.Summary{}, failure("offsite_configuration_invalid")
	}
	c, err := loadConfig(configPath)
	if err != nil {
		return backup.Summary{}, err
	}
	// Session startup reclaims its workspace and close removes it. Recovery
	// output must be independent of that owned state, including prefix aliases.
	resolved, state := resolvePrefix(destination), resolvePrefix(c.StateDir)
	if resolved == state || strings.HasPrefix(resolved, state+string(filepath.Separator)) {
		return backup.Summary{}, failure("offsite_configuration_invalid")
	}
	duration, _ := time.ParseDuration(c.Timeout)
	ctx, cancel := context.WithTimeout(ctx, duration)
	defer cancel()
	s, err := openSession(c, nil)
	if err != nil {
		return backup.Summary{}, err
	}
	defer s.close()
	result, err := s.fetch(ctx, id, destination)
	return result, publicFailure(err)
}

func (s *session) fetch(ctx context.Context, id, destination string) (result backup.Summary, err error) {
	var latest *Receipt
	if id == "" {
		r, e := s.receiptAt(ctx, s.c.Remote+"/"+s.c.InstanceID+"/latest.json")
		if e != nil {
			return result, e
		}
		latest = &r
		id = r.ID
	}
	r, err := s.remoteReceipt(ctx, Receipt{ID: id})
	if err != nil {
		return result, err
	}
	if latest != nil && *latest != r {
		return result, failure("offsite_remote_conflict")
	}
	if err = receiptTransferSize(ctx, r, s.c); err != nil {
		return result, err
	}
	if err = os.Mkdir(destination, 0700); err != nil {
		if errors.Is(err, os.ErrExist) {
			return result, failure("offsite_destination_exists")
		}
		return result, failure("offsite_storage_unavailable")
	}
	complete := false
	defer func() {
		if !complete {
			os.RemoveAll(destination)
		}
	}()
	archive := filepath.Join(s.work, "fetch.tar.gz")
	if err = s.downloadArchive(ctx, r, archive); err != nil {
		return result, err
	}
	if result, err = unpack(ctx, archive, destination, r, s.c); err != nil {
		return result, err
	}
	if err = syncDir(destination); err != nil {
		return result, err
	}
	// Persist the new destination's directory entry as well as its contents.
	if err = syncDir(filepath.Dir(destination)); err != nil {
		return result, err
	}
	complete = true
	return result, nil
}

// Transport absence is an operator recovery result, never a daemon-start error.
func publicFailure(err error) error {
	if errors.Is(err, notFound) {
		return failure("offsite_backup_not_found")
	}
	return err
}

func (s *session) downloadArchive(ctx context.Context, r Receipt, path string) error {
	if s.batch != nil {
		if err := s.batch.admit(filepath.Dir(path), r.ArchiveBytes); err != nil {
			return err
		}
	}
	return s.transport.get(ctx, s.object(r, "archive.tar.gz"), path, r.ArchiveBytes)
}
