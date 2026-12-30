package backup

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"time"
	"unicode"

	"github.com/FireController-FireDevOps/FireController/internal/backupphase"
	"github.com/FireController-FireDevOps/FireController/internal/core"
)

const managedSettlementTimeout = 5 * time.Second

// managedStartupTimeout bounds the startup guard, source validation and status
// write. Their reads scale with the database, and a busy host has slowed them
// past five seconds: the daemon then exited and crash-looped until load eased.
const managedStartupTimeout = 2 * time.Minute

// DefaultMaxBytes bounds retained managed copies, not transient snapshot space.
const DefaultMaxBytes int64 = 5 << 30

type ScheduleConfig struct {
	PhaseLease  string        `json:"-"`
	MaxBytes    int64         `json:"max_bytes,omitempty"`
	Destination string        `json:"destination"`
	Interval    time.Duration `json:"interval"`
	Timeout     time.Duration `json:"timeout"`
	Keep        int           `json:"keep"`
}

// ValidateScheduleConfig is side-effect-free, including for a new installation.
func ValidateScheduleConfig(dataDir string, cfg ScheduleConfig) (ScheduleConfig, error) {
	return normalizeScheduleConfig(dataDir, cfg, true)
}
func normalizeScheduleConfig(dataDir string, cfg ScheduleConfig, inspect bool) (ScheduleConfig, error) {
	if cfg == (ScheduleConfig{}) {
		return cfg, nil
	}
	if cfg.Destination == "" || strings.TrimSpace(cfg.Destination) != cfg.Destination || len(cfg.Destination) > 2048 || strings.IndexFunc(cfg.Destination, unicode.IsControl) >= 0 || cfg.Interval < time.Minute || cfg.Interval > 30*24*time.Hour || cfg.Keep < 1 || cfg.Keep > 1000 || cfg.Timeout < 0 || cfg.Timeout > 24*time.Hour || cfg.MaxBytes < 0 {
		return ScheduleConfig{}, core.Fail("configuration_invalid", "Supply a private backup destination, interval from one minute to thirty days, keep from one to one thousand, a positive timeout no greater than twenty-four hours, and a nonnegative retained-byte budget (zero uses 5 GiB).", 400)
	}
	if cfg.PhaseLease != "" && (len(cfg.PhaseLease) > 2048 || strings.IndexFunc(cfg.PhaseLease, unicode.IsControl) >= 0 || !filepath.IsAbs(cfg.PhaseLease) || filepath.Clean(cfg.PhaseLease) != cfg.PhaseLease || inspect && (within(cfg.PhaseLease, cfg.Destination) || dataDir != "" && within(cfg.PhaseLease, dataDir))) {
		return ScheduleConfig{}, invalid()
	}
	if cfg.Timeout == 0 {
		cfg.Timeout = 5 * time.Minute
	}
	destination, err := filepath.Abs(cfg.Destination)
	if err != nil || len(destination) > 2048 {
		return ScheduleConfig{}, invalid()
	}
	// Stored history remains readable independently of this machine's VFS and
	// destination filesystem. Only new active configuration needs this preflight.
	if inspect {
		if err = validateBundleDestination(destination); err != nil {
			return ScheduleConfig{}, err
		}
	}
	cfg.Destination = destination
	if !scheduleStatusFits(cfg) {
		return ScheduleConfig{}, core.Fail("configuration_invalid", "The backup configuration cannot fit the bounded operator status with retained history.", 400)
	}
	if dataDir != "" {
		source, err := filepath.Abs(dataDir)
		if err != nil || within(source, destination) || within(destination, source) {
			return ScheduleConfig{}, invalid()
		}
	}
	if inspect {
		for p := destination; ; p = filepath.Dir(p) {
			info, err := os.Lstat(p)
			if err == nil {
				// The selected destination must remain real/private. Existing
				// higher components may be directory aliases, as in Create.
				if p != destination {
					info, err = os.Stat(p)
					if err != nil {
						return ScheduleConfig{}, invalid()
					}
				}
				if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 || p == destination && runtime.GOOS != "windows" && info.Mode().Perm()&0077 != 0 {
					return ScheduleConfig{}, invalid()
				}
			} else if !os.IsNotExist(err) {
				return ScheduleConfig{}, invalid()
			}
			if filepath.Dir(p) == p {
				break
			}
		}
	}
	return cfg, nil
}

type Manager struct {
	phaseLease string
	store      *core.Store
	dataDir    string
	config     ScheduleConfig
	next       time.Time
	grace      time.Duration
	running    atomic.Bool
	now        func() time.Time
	wait       func(context.Context, time.Duration) error
	create     func(context.Context, *core.Store, string, string) (createdBundle, error)
	remove     func(context.Context, string, Manifest) error
	// validated is the bundle this process created and fully validated,
	// so the retention pass right after need not validate it again.
	validated createdBundle
}

func scheduleWait(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return ctx.Err()
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}
func managedStamp(t time.Time) string { return t.UTC().Format(time.RFC3339Nano) }

// Attempt timestamps are effective recording facts. A local clock rollback
// must not turn a retained start into an invalid negative-duration status.
func managedFinish(started string, now time.Time) string {
	start, _ := time.Parse(time.RFC3339Nano, started)
	if now.Before(start) {
		return started
	}
	return managedStamp(now)
}
func safeManaged(err error) error {
	var e *core.Error
	if errors.As(err, &e) && managedReason(e.Code) {
		return core.Fail(e.Code, "The managed backup attempt failed; inspect operator backup status and the private destination.", 503)
	}
	return unavailable()
}

// ManagerOption adjusts how NewManager starts.
type ManagerOption func(*managerOptions)

type managerOptions struct {
	sourceValidated bool
	startupGrace    time.Duration
}

// WithSourceValidated records that the daemon already ran ValidateSource on
// this data directory before it took the daemon lock (a zero-gap handover
// preflight), so startup does not repeat the full scan. Each backup attempt
// still validates its source.
func WithSourceValidated() ManagerOption {
	return func(o *managerOptions) { o.sourceValidated = true }
}

// WithStartupGrace keeps a due backup from starting while a just-restarted
// daemon is still filling its caches. The delay counts from when the backup
// fell due, so repeated restarts cannot keep pushing it back.
func WithStartupGrace(d time.Duration) ManagerOption {
	return func(o *managerOptions) { o.startupGrace = d }
}

func NewManager(store *core.Store, dataDir string, cfg ScheduleConfig, options ...ManagerOption) (*Manager, error) {
	var opts managerOptions
	for _, option := range options {
		option(&opts)
	}
	if store == nil {
		return nil, unavailable()
	}
	cfg, err := ValidateScheduleConfig(dataDir, cfg)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), managedStartupTimeout)
	defer cancel()
	if err = CheckDataDirectory(dataDir); err != nil {
		return nil, err
	}
	if err = StartupGuard(ctx, store); err != nil {
		return nil, err
	}
	if cfg.Destination != "" && !opts.sourceValidated {
		if err = ValidateSource(ctx, dataDir); err != nil {
			return nil, err
		}
	}
	var path string
	if err = store.DB().QueryRowContext(ctx, `SELECT file FROM pragma_database_list WHERE name='main'`).Scan(&path); err != nil {
		return nil, unavailable()
	}
	chosen, e := privateFile(filepath.Join(dataDir, "firecontroller.sqlite"))
	actual, ae := privateFile(path)
	if e != nil || ae != nil || !os.SameFile(chosen, actual) {
		return nil, invalid()
	}
	if err = EnsureManagedSchema(ctx, store); err != nil {
		return nil, err
	}
	phaseLease := cfg.PhaseLease
	cfg.PhaseLease = "" // Runtime custody is not restored authority or a backup-format change.
	m := &Manager{phaseLease: phaseLease, grace: opts.startupGrace, store: store, dataDir: dataDir, config: cfg, now: time.Now, wait: scheduleWait, remove: removeManagedBundle}
	m.create = m.createRecorded
	staleSchema := cfg.Destination != "" && m.retainedSchemaMismatch(ctx)
	now := time.Now().UTC()
	err = store.BackgroundWrite(ctx, func(ctx context.Context, tx *sql.Tx) error {
		old, err := loadManaged(ctx, tx)
		if err != nil {
			return err
		}
		recovery, err := readRecoveryStatus(ctx, tx)
		if err != nil {
			return err
		}
		// The singleton may be inherited from a predecessor. Its history stays
		// visible, but its due time cannot schedule this new instance's work.
		currentGeneration := old != nil && (old.SourceInstanceID == store.InstanceID() || old.SourceInstanceID == "" && recovery.State == "ordinary")
		r := managedRecord{Configuration: cfg, SourceInstanceID: store.InstanceID()}
		if old != nil {
			r.Status = old.Status
		}
		s := &r.Status
		interrupted := false
		if s.State == "running" {
			if s.LastAttempt != nil && s.LastAttempt.State == "running" {
				interrupted = true
				origin := s.LastAttempt.SourceInstanceID
				if origin == "" {
					origin = old.SourceInstanceID
				}
				s.LastAttempt = &AttemptStatus{StartedAt: s.LastAttempt.StartedAt, FinishedAt: managedFinish(s.LastAttempt.StartedAt, now), State: "interrupted", Reason: "backup_interrupted", SourceInstanceID: origin}
			} else if s.LastAttempt != nil && s.LastAttempt.State == "complete" && !retentionSettledAfter(s.Retention, s.LastAttempt.FinishedAt) {
				s.Retention = &RetentionStatus{AttemptedAt: managedStamp(now), State: "failed", Reason: "backup_retention_interrupted"}
			}
		}
		s.Destination, s.Keep = cfg.Destination, cfg.Keep
		s.Interval, s.Timeout, s.NextAttemptAt = "", "", ""
		s.State = "disabled"
		if cfg.Destination != "" {
			s.State, s.Interval, s.Timeout = "scheduled", cfg.Interval.String(), cfg.Timeout.String()
			m.next = now.Add(cfg.Interval)
			if currentGeneration && old.Configuration == cfg && old.Status.NextAttemptAt != "" {
				m.next, _ = time.Parse(time.RFC3339Nano, old.Status.NextAttemptAt)
			} else if currentGeneration && interrupted {
				// A restart (usually a deploy) cut this attempt short: run it
				// again now rather than a whole interval later.
				m.next = now
			} else if currentGeneration && s.LastAttempt != nil && s.LastAttempt.FinishedAt != "" {
				if s.LastAttempt.SourceInstanceID == store.InstanceID() || s.LastAttempt.SourceInstanceID == "" && recovery.State == "ordinary" {
					finish, _ := time.Parse(time.RFC3339Nano, s.LastAttempt.FinishedAt)
					m.next = finish.Add(cfg.Interval)
				}
			}
			if staleSchema && m.next.After(now) {
				m.next = now
			}
			s.NextAttemptAt = managedStamp(m.next)
		}
		return storeManaged(ctx, tx, r)
	})
	if err != nil {
		return nil, safeManaged(err)
	}
	return m, nil
}

// A version probe is enough to advance the schedule. The normal worker still
// owns snapshot creation, verification and retention.
func (m *Manager) retainedSchemaMismatch(parent context.Context) bool {
	ctx, cancel := context.WithTimeout(parent, managedSettlementTimeout)
	defer cancel()
	var id string
	err := m.store.DB().QueryRowContext(ctx, `SELECT id FROM managed_backup_bundles
		WHERE destination=? AND source_instance_id=? AND state='retained'
		ORDER BY sequence DESC LIMIT 1`, m.config.Destination, m.store.InstanceID()).Scan(&id)
	if err != nil || !backupID.MatchString(id) {
		return false
	}
	path := filepath.Join(m.config.Destination, id)
	if privateDirectory(path, false) != nil {
		return false
	}
	db, err := openSnapshot(ctx, filepath.Join(path, "firecontroller.sqlite"))
	if err != nil {
		return false
	}
	defer db.Close()
	matches, err := schemaVersionsMatch(ctx, db)
	return err == nil && ctx.Err() == nil && !matches
}

func (m *Manager) update(ctx context.Context, fn func(*managedRecord, *sql.Tx) error) error {
	return m.store.BackgroundWrite(ctx, func(ctx context.Context, tx *sql.Tx) error {
		r, err := loadManaged(ctx, tx)
		if err != nil {
			return err
		}
		if r == nil || r.Configuration != m.config {
			return invalid()
		}
		if err = fn(r, tx); err != nil {
			return err
		}
		return storeManaged(ctx, tx, *r)
	})
}

// Run owns one serial worker. Per-attempt failures are reported once, followed
// by the configured interval; cancellation stops only this owned local worker.
func (m *Manager) Run(ctx context.Context, report func(error)) error {
	if m == nil || ctx == nil {
		return invalid()
	}
	if !m.running.CompareAndSwap(false, true) {
		return core.Fail("backup_running", "The managed backup worker is already running.", 409)
	}
	defer m.running.Store(false)
	if m.config.Destination == "" {
		return nil
	}
	started := m.now()
	for {
		begin := m.next
		// Later attempts fall due after this window, so only the first waits.
		if settled := started.Add(m.grace); begin.Before(settled) {
			if begin = begin.Add(m.grace); begin.After(settled) {
				begin = settled
			}
		}
		if err := m.wait(ctx, begin.Sub(m.now())); err != nil {
			if ctx.Err() != nil {
				return nil
			}
			return unavailable()
		}
		if ctx.Err() != nil {
			return nil
		}
		due := m.next
		err := m.attempt(ctx)
		m.next = m.now().Add(m.config.Interval)
		if errors.Is(err, errDeployCancelled) {
			m.next, err = m.now().Add(deployRetryDelay), nil
		}
		if ctx.Err() != nil {
			// Shutdown (usually a deploy) cut the attempt or its lease wait
			// short: keep the due time so the next instance runs it at once.
			m.next = due
		}
		settle, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		saved := m.update(settle, func(r *managedRecord, _ *sql.Tx) error {
			r.Status.State = "scheduled"
			r.Status.NextAttemptAt = managedStamp(m.next)
			return nil
		})
		cancel()
		if err == nil {
			err = saved
		}
		if err != nil && report != nil {
			report(safeManaged(err))
		}
		if ctx.Err() != nil {
			return nil
		}
	}
}

// Terminal outcome transactions also settle worker state. A crash before Run's
// outer scheduling update therefore cannot reinterpret a saved result as an
// unfinished phase, including when the local clock moves backward.
func (m *Manager) settleAttemptStatus(r *managedRecord) {
	r.Status.State = "scheduled"
	r.Status.NextAttemptAt = managedStamp(m.now().Add(m.config.Interval))
}

// Older running records can contain a terminal result committed before the
// separate scheduler update. Preserve that result instead of inventing failure.
func retentionSettledAfter(r *RetentionStatus, finished string) bool {
	if r == nil {
		return false
	}
	at, aok := canonicalTime(r.AttemptedAt)
	end, eok := canonicalTime(finished)
	return aok && eok && !at.Before(end)
}

// Registration records a completed creation and clears retention in one
// transaction. A failed maintenance-start write may leave exactly this state
// even after Run settles the due time; nil is not proof that pruning finished.
func maintenancePending(s Status, instance string) bool {
	if s.Retention != nil {
		return s.Retention.State != "complete"
	}
	return s.LastAttempt != nil && s.LastAttempt.State == "complete" &&
		(s.LastAttempt.SourceInstanceID == "" || s.LastAttempt.SourceInstanceID == instance)
}

// errDeployCancelled reports an attempt a deploy cancelled. It is not a
// failure: the backup is still due and runs again shortly instead of a whole
// interval later, so frequent deploys cannot leave the copy stale.
var errDeployCancelled = errors.New("managed backup cancelled by deploy")

// deployRetryDelay keeps a retry from spinning while the deploy still holds
// its cancellation request; the retry then waits for custody like any attempt.
const deployRetryDelay = time.Minute

func (m *Manager) attempt(parent context.Context) error {
	parent, stop, watchErr := backupphase.WatchDeploy(parent, m.phaseLease)
	if watchErr != nil {
		return unavailable()
	}
	defer stop()
	release, leaseErr := backupphase.Acquire(parent, m.phaseLease)
	if leaseErr != nil {
		if managedStop(parent, leaseErr) == backupphase.DeployStop {
			return errDeployCancelled
		}
		return unavailable()
	}
	defer release()
	carryKeeperWarning := false
	// An incomplete pass must be resumed before more snapshot
	// growth. The same serial worker owns this bounded phase; no second job
	// or unverified cache is created. Once maintenance completes, normal
	// creation proceeds immediately with its unchanged phase budget.
	readCtx, readDone := context.WithTimeout(parent, managedSettlementTimeout)
	prior, readErr := loadManaged(readCtx, m.store.DB())
	readStop := managedStop(readCtx, readErr)
	readDone()
	if readErr != nil {
		if readStop == backupphase.DeployStop {
			return errDeployCancelled
		}
		return readErr
	}
	if prior != nil && prior.SourceInstanceID == m.store.InstanceID() && maintenancePending(prior.Status, m.store.InstanceID()) {
		if prior.Status.LastAttempt == nil {
			// Legacy retention-only history cannot be labelled as a running
			// creation. With no owned files there is no maintenance to perform;
			// otherwise preserve custody and surface the missing history.
			check, done := context.WithTimeout(parent, managedSettlementTimeout)
			var owned int
			e := m.store.DB().QueryRowContext(check, `SELECT EXISTS(SELECT 1 FROM managed_backup_bundles WHERE destination=? AND source_instance_id=? AND state!='deleted')`, m.config.Destination, m.store.InstanceID()).Scan(&owned)
			done()
			if e != nil {
				return unavailable()
			}
			if owned != 0 {
				return core.Fail("backup_retention_failed", "Managed maintenance requires retained creation history; existing owned bundles are preserved.", 503)
			}
		} else if err := m.maintainCarrying(parent, false); err != nil {
			// Unfinished or failed maintenance deletes nothing more, but it no
			// longer stops fresh copies while the retained bytes, bad copies
			// included, are under budget. This replaces 56ff5d49's rule that
			// any maintenance debt blocked growth (Ben, 11 Dec 2026).
			if parent.Err() != nil {
				return err
			}
			check, done := context.WithTimeout(parent, m.config.Timeout)
			exhausted, budgetErr := m.retainedByteBudgetReached(check)
			done()
			if budgetErr != nil || exhausted {
				return err
			}
			// Keep the set-aside warning visible past this attempt's own
			// clean follow-up pass, so the operator alert is not lost.
			carryKeeperWarning = errors.Is(err, errManagedRetentionKeeperDropped)
		}
	}
	if backupphase.ContextStop(parent) == backupphase.DeployStop {
		return errDeployCancelled
	}
	ctx, cancel := context.WithTimeout(parent, m.config.Timeout)
	defer cancel()
	start := managedStamp(m.now())
	err := m.update(ctx, func(r *managedRecord, _ *sql.Tx) error {
		r.Status.State = "running"
		r.Status.NextAttemptAt = ""
		r.Status.LastAttempt = &AttemptStatus{StartedAt: start, State: "running", SourceInstanceID: m.store.InstanceID()}
		return nil
	})
	if err != nil {
		if managedStop(ctx, err) == backupphase.DeployStop {
			return errDeployCancelled
		}
		return err
	}
	var result createdBundle
	m.validated = createdBundle{}
	registration := false
	err = m.settleCreation(ctx)
	if err == nil {
		err = m.admitSnapshotGrowth(ctx)
	}
	if err == nil {
		result, err = m.create(ctx, m.store, m.dataDir, m.config.Destination)
	}
	if err == nil {
		// Creation already verified these exact bytes. Settlement must not use
		// an expired snapshot context or rescan a potentially large bundle.
		settle, done := context.WithTimeout(context.Background(), managedSettlementTimeout)
		err = m.registerCreatedCarrying(settle, result, start, carryKeeperWarning)
		done()
		registration = err != nil
		if !registration {
			m.validated = result
		}
	}
	if err != nil {
		stopReason := managedStop(ctx, err)
		reason := "backup_unavailable"
		state := "failed"
		if registration {
			reason = "backup_registration_failed"
		} else if stopReason == backupphase.DeployStop {
			state, reason = backupphase.CancelledByDeploy, ""
		} else if stopReason != backupphase.NoStop && stopReason == backupphase.ContextStop(ctx) {
			reason = "backup_interrupted"
			state = "interrupted"
		} else {
			var e *core.Error
			if errors.As(err, &e) && managedReason(e.Code) {
				reason = e.Code
			}
		}
		settle, done := context.WithTimeout(context.Background(), 5*time.Second)
		defer done()
		saveErr := m.update(settle, func(r *managedRecord, _ *sql.Tx) error {
			r.Status.LastAttempt = &AttemptStatus{StartedAt: start, FinishedAt: managedFinish(start, m.now()), State: state, Reason: reason, SourceInstanceID: m.store.InstanceID()}
			m.settleAttemptStatus(r)
			if state == backupphase.CancelledByDeploy {
				r.Status.NextAttemptAt = managedStamp(m.now().Add(deployRetryDelay))
			}
			return nil
		})
		if saveErr != nil {
			return saveErr
		}
		if state == backupphase.CancelledByDeploy {
			return errDeployCancelled
		}
		return safeManaged(err)
	}
	return m.maintainCarrying(parent, carryKeeperWarning)
}

// maintainCarrying runs one maintenance pass. carryKeeperWarning keeps a
// keeper set aside earlier in the same attempt reported even when this pass
// is clean; a later attempt's clean pass clears it.
func (m *Manager) maintainCarrying(parent context.Context, carryKeeperWarning bool) error {
	return m.maintainWithRetention(parent, carryKeeperWarning, m.retain)
}

func (m *Manager) maintainWithRetention(parent context.Context, carryKeeperWarning bool, retain func(context.Context) error) error {
	// Creation proves the keeper only for this immediate pass. A failed
	// admission can leave the directory intact until a much later retry.
	defer func() { m.validated = createdBundle{} }()
	// Persist activity before hashing; retain prior maintenance debt until a
	// complete pass, including across cancellation, restart or a true error.
	startCtx, startDone := context.WithTimeout(context.WithoutCancel(parent), managedSettlementTimeout)
	startErr := m.update(startCtx, func(r *managedRecord, _ *sql.Tx) error {
		r.Status.State, r.Status.NextAttemptAt = "running", ""
		return nil
	})
	startDone()
	if startErr != nil {
		return startErr
	}
	// Retention has its own bounded phase budget, still owned by this worker's
	// parent cancellation rather than detached from shutdown.
	retentionCtx, cancelRetention := context.WithTimeout(parent, m.config.Timeout)
	err := retain(retentionCtx)
	deployCancelled := !carryKeeperWarning && managedStop(retentionCtx, err) == backupphase.DeployStop
	cancelRetention()
	if deployCancelled {
		// A retry is safe only when no deletion is waiting for settlement.
		check, done := context.WithTimeout(context.WithoutCancel(parent), managedSettlementTimeout)
		held, checkErr := m.deletionCustodyHeld(check)
		done()
		deployCancelled = checkErr == nil && !held
	}
	if err == nil && carryKeeperWarning {
		err = errManagedRetentionKeeperDropped
	}
	if errors.Is(err, errManagedRetentionSafetyFloor) {
		// The capacity warning does not imply unsettled deletion custody.
		// A later successful snapshot can replace the oversize safety copy.
		err = nil
	}
	stamp := managedStamp(m.now())
	settle, done := context.WithTimeout(context.Background(), 5*time.Second)
	defer done()
	saveErr := m.update(settle, func(r *managedRecord, _ *sql.Tx) error {
		m.settleAttemptStatus(r)
		if deployCancelled {
			// Leave any existing real failure visible until a full pass succeeds.
			if r.Status.Retention == nil || r.Status.Retention.State != "failed" {
				r.Status.Retention = &RetentionStatus{AttemptedAt: stamp, State: backupphase.CancelledByDeploy}
			}
		} else if err != nil {
			r.Status.Retention = &RetentionStatus{AttemptedAt: stamp}
			r.Status.Retention.State = "failed"
			r.Status.Retention.Reason = "backup_retention_failed"
		} else {
			r.Status.Retention = &RetentionStatus{AttemptedAt: stamp, State: "complete"}
		}
		return nil
	})
	if saveErr != nil {
		return saveErr
	}
	if deployCancelled {
		return errDeployCancelled
	}
	if errors.Is(err, errManagedRetentionKeeperDropped) {
		return errors.Join(errManagedRetentionKeeperDropped, core.Fail("backup_retention_failed", "A protected backup was missing or corrupt; it was set aside without deletion and newer backups replace it.", 503))
	}
	if err != nil {
		return core.Fail("backup_retention_failed", "Managed retention failed; the newest verified backup remains retained.", 503)
	}
	return nil
}

func (m *Manager) registerCreatedCarrying(ctx context.Context, b createdBundle, started string, carryKeeperWarning bool) error {
	current, err := os.Lstat(b.Path)
	if err != nil || b.owned == nil || !os.SameFile(b.owned, current) || !current.IsDir() || current.Mode()&os.ModeSymlink != 0 || filepath.Dir(b.Path) != m.config.Destination || b.SourceInstanceID != m.store.InstanceID() || b.manifest.ID != b.ID || b.manifest.SourceInstanceID != b.SourceInstanceID || !digest.MatchString(b.hash) {
		return invalid()
	}
	err = m.update(ctx, func(r *managedRecord, tx *sql.Tx) error {
		if e := m.insertCreated(ctx, tx, b); e != nil {
			return e
		}
		r.Status.LastSuccess = &b.Summary
		// A newly registered creation starts its own unsettled pruning phase.
		// Wall-clock ordering cannot attribute the previous pass's result.
		if !carryKeeperWarning {
			r.Status.Retention = nil
		}
		r.Status.LastAttempt = &AttemptStatus{StartedAt: started, FinishedAt: managedFinish(started, m.now()), State: "complete", SourceInstanceID: m.store.InstanceID()}
		return nil
	})
	if err == nil {
		return nil
	}
	// Use a fresh bounded read after BackgroundWrite has returned. Neither a
	// missing row nor an unavailable read authorizes deletion or a new copy.
	read, cancel := context.WithTimeout(context.Background(), managedSettlementTimeout)
	defer cancel()
	tx, readErr := m.store.DB().BeginTx(read, &sql.TxOptions{ReadOnly: true})
	if readErr != nil {
		return err
	}
	defer tx.Rollback()
	var destination, instance, hash, state string
	readErr = tx.QueryRowContext(read, `SELECT destination,source_instance_id,manifest_sha256,state FROM managed_backup_bundles WHERE id=?`, b.ID).Scan(&destination, &instance, &hash, &state)
	if readErr != nil || destination != m.config.Destination || instance != b.SourceInstanceID || hash != b.hash || state != "retained" {
		return err
	}
	r, readErr := loadManaged(read, tx)
	if readErr != nil || r == nil || r.Status.LastSuccess == nil || *r.Status.LastSuccess != b.Summary {
		return err
	}
	return nil
}

// A returned transaction error does not prove rollback. Recover only an exact
// committed row plus its atomic success record; otherwise preserve the bundle.
func (m *Manager) registerCreated(ctx context.Context, b createdBundle, started string) error {
	return m.registerCreatedCarrying(ctx, b, started, false)
}

func (m *Manager) maintain(parent context.Context) error { return m.maintainCarrying(parent, false) }
