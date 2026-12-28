package instancehealth

import (
	"bufio"
	"context"
	"crypto/sha256"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/backuphealth"
	"github.com/FireController-FireDevOps/FireController/internal/core"
)

const (
	Tick                = 5 * time.Minute
	unknownGrace        = time.Hour
	backupEscalate      = 24 * time.Hour
	stuckAfter          = 2 * time.Hour
	stuckLimit          = 50
	stuckRecoveryLimit  = 200
	diskWarnPercent     = 15
	diskCriticalPercent = 5
	memoryWarnPercent   = 85
	memoryWarnTicks     = 3
	reportEscalate      = 24 * time.Hour
	inboxNoticeTimeout  = 5 * time.Second
)

// ErrScheduledPush reports a failed scheduled notification without retaining
// provider error text, which can contain the private topic URL.
var ErrScheduledPush = errors.New("scheduled health notification failed")

// ErrBranchPushReceipt distinguishes an accepted branch notification from a
// failed send when the durable delivery receipt could not be recorded.
var ErrBranchPushReceipt = errors.New("accepted branch health notification receipt could not be recorded")

// ErrBranchPushWatchRead identifies branch opening eligibility read failures.
var ErrBranchPushWatchRead = errors.New("branch health notification watch state could not be read")

// ErrBranchPushClearanceFallback marks a failed clearance pass before delivery.
var ErrBranchPushClearanceFallback = errors.New("branch health clearance fallback did not complete")

// ErrScheduledInbox marks failure of the independent inbox notice pass.
var ErrScheduledInbox = errors.New("scheduled health inbox notice failed")

// ErrBranchContactDelivery marks an isolated branch contact write failure.
var ErrBranchContactDelivery = errors.New("scheduled branch contact notice failed")

// Config selects the facts the monitor reads. Paths are operator files; the
// monitor never lists directories or contacts storage providers.
type Config struct {
	BranchCI     func(context.Context, string) BranchCIReader
	DataDir      string
	OffsiteFiles []string
	CgroupDir    string
	LocalBackup  func(context.Context, *sql.Tx) (backuphealth.LocalRecord, error)
	Pusher       *Pusher
	Report       func(error)
	Now          func() time.Time
}

// Monitor runs the periodic health detectors on one goroutine.
type Monitor struct {
	store  *core.Store
	config Config

	mu                    sync.Mutex
	unknownSince          map[string]time.Time
	memoryHigh            int
	memoryDir             string
	lastTestPush          time.Time
	branchNext            uint64 // rotates the first provider read across budget-limited passes
	branchWitnesses       branchAttemptWitnessCache
	clearanceAfter        struct{ resolvedAt, id string } // bounded in-memory reserved-slot cursor
	clearOnlyAfter        [branchDelivery + 1]struct{ resolvedAt, id string }
	clearanceDisplacement [branchDelivery + 1]uint64
	normalPushAfter       [branchDelivery + 1]struct {
		lowerPriority, previouslySent bool
		lastPushAt, id                string
	}

	// Serialize recovery pagination and publish its checkpoint only after
	// detector reconciliation commits.
	recoveryMu    sync.Mutex
	recoveryAfter string

	branchReconcileMu   sync.Mutex
	branchRecoveryAfter string
	pushMu              sync.Mutex

	// Keep independent committed cursors for the scheduled notice filters.
	inboxOnce  sync.Once
	inboxGate  chan struct{}
	inboxAfter [3]string
}

func New(store *core.Store, config Config) *Monitor {
	if config.Now == nil {
		config.Now = time.Now
	}
	if config.Report == nil {
		config.Report = func(error) {}
	}
	return &Monitor{store: store, config: config, unknownSince: map[string]time.Time{}}
}

// Run checks once at start and then every Tick until ctx ends.
func (m *Monitor) Run(ctx context.Context) <-chan struct{} {
	done := make(chan struct{})
	go func() {
		defer close(done)
		timer := time.NewTimer(30 * time.Second)
		defer timer.Stop()
		m.reportDelivery(ctx, m.deliverInbox(ctx, m.config.Now().UTC(), true))
		for {
			select {
			case <-ctx.Done():
				return
			case <-timer.C:
			}
			checkErr, inboxErr, pushErr := m.check(ctx)
			m.reportDelivery(ctx, checkErr)
			m.reportDelivery(ctx, inboxErr)
			m.reportDelivery(ctx, pushErr)
			timer.Reset(Tick)
		}
	}()
	return done
}

func (m *Monitor) reportDelivery(ctx context.Context, err error) {
	if err != nil && ctx.Err() == nil {
		m.config.Report(err)
	}
}

// Check commits the detector results before attempting both notification channels.
func (m *Monitor) Check(ctx context.Context) error {
	checkErr, inboxErr, pushErr := m.check(ctx)
	return errors.Join(checkErr, inboxErr, pushErr)
}

func (m *Monitor) check(ctx context.Context) (checkErr, inboxErr, pushErr error) {
	now := m.config.Now().UTC()
	checkErr = m.reconcileDetectors(ctx, now)
	if checkErr == nil {
		// Deliver unrelated issues before remote polling only when their own
		// observations committed. Branch detection has a separate transaction.
		inboxErr = m.deliverInboxFor(ctx, now, false, nonBranchDelivery)
		pushErr = m.pushFor(ctx, now, nonBranchDelivery, false)
	}
	if ctx.Err() != nil {
		return checkErr, inboxErr, pushErr
	}
	if m.config.BranchCI == nil {
		// Persisted branch clearances remain deliverable without polling.
		if ctx.Err() == nil {
			pushErr = errors.Join(pushErr, m.pushFor(ctx, now, branchDelivery, true))
		}
	} else if m.branchReconcileMu.TryLock() {
		defer m.branchReconcileMu.Unlock()
		branchNow := m.config.Now().UTC()
		branchCommitted, branchErr := m.reconcileBranchDetector(ctx, branchNow)
		if branchCommitted {
			var contactErr error
			branchErr, contactErr = splitBranchContactDelivery(branchErr)
			inboxErr = errors.Join(inboxErr, contactErr, m.deliverInboxFor(ctx, branchNow, false, branchDelivery))
			pushErr = errors.Join(pushErr, m.pushFor(ctx, branchNow, branchDelivery, false))
		} else {
			// A committed clearance does not depend on a new branch observation.
			pushErr = errors.Join(pushErr, m.pushFor(ctx, branchNow, branchDelivery, true))
		}
		checkErr = errors.Join(checkErr, branchErr)
	}
	return checkErr, inboxErr, pushErr
}

// Separate delivery diagnostics only after the detector's transaction commits.
func splitBranchContactDelivery(err error) (detector, delivery error) {
	if joined, ok := err.(interface{ Unwrap() []error }); ok {
		for _, issue := range joined.Unwrap() {
			if errors.Is(issue, ErrBranchContactDelivery) {
				delivery = errors.Join(delivery, issue)
			} else {
				detector = errors.Join(detector, issue)
			}
		}
		return
	}
	if errors.Is(err, ErrBranchContactDelivery) {
		return nil, err
	}
	return err, nil
}

func (m *Monitor) reconcileBranchDetector(ctx context.Context, now time.Time) (bool, error) {
	f, err := m.branchCI(ctx)
	if err != nil {
		return false, err
	}
	var isolated []error
	var recoveryNext string
	err = m.store.BackgroundWrite(ctx, func(ctx context.Context, tx *sql.Tx) error {
		if err := reconcileBranchStates(ctx, tx, &f, &isolated, now); err != nil {
			return err
		}
		var err error
		f.recovered, recoveryNext, err = recoverableBranchIssues(ctx, tx, m.branchRecoveryAfter)
		if err != nil {
			return err
		}
		f.recovered = slices.DeleteFunc(f.recovered, func(issue Issue) bool {
			return unreadableBranchIssueProject(issue.Subject, f.branches.unreadable)
		})
		return reconcileFindings(ctx, tx, now, []finding{f})
	})
	if err == nil {
		m.branchRecoveryAfter = recoveryNext
	}
	// An isolated contact failure can coexist with a committed issue. Only
	// the failed detector commit makes branch delivery unsafe this pass.
	if err != nil {
		return false, err
	}
	return true, errors.Join(isolated...)
}

func persistBranchOperatorOpening(ctx context.Context, tx *sql.Tx, subject string, transition branchOperatorOpening, newOccurrence bool) error {
	issue, err := openBranchEpisode(ctx, tx, subject)
	if err != nil {
		return err
	}
	if issue.ID == "" {
		return nil
	}
	old, err := readBranchOperatorOpening(ctx, tx, subject)
	if err != nil {
		return err
	}
	if old.Issue == issue.ID && (!newOccurrence || len(old.Delivered) > 0 || issue.NotifiedAt != "") {
		return nil
	}
	// A prior contact receipt covers this opening only while its
	// exact failure occurrence is still the one awaiting delivery.
	// A partial observation that kept the prior cohort must not retire
	// contact coverage. A previously sent exact cohort also remains covered
	// when a complete observation prunes older retained failures.
	sameFailureSet := old.FailureSet != "" && old.FailureSet == transition.FailureSet
	if old.Issue == issue.ID && newOccurrence && old.Transition != transition.Transition && !sameFailureSet {
		if _, err := tx.ExecContext(ctx, `DELETE FROM metadata WHERE key=?`, branchOpeningKey(subject)); err != nil {
			return err
		}
	}
	transition.Issue = issue.ID
	transition.ContactCursor, err = branchContactCursor(ctx, tx, transition.contactSubject)
	if err != nil {
		return err
	}
	if err := writeBranchOperatorOpening(ctx, tx, subject, transition); err != nil {
		return err
	}
	return nil
}

func (m *Monitor) reconcileDetectors(ctx context.Context, now time.Time) error {
	findings := []finding{m.offsite(now), m.disk(), m.memory()}
	m.recoveryMu.Lock()
	defer m.recoveryMu.Unlock()
	var recoveryNext string
	err := m.store.BackgroundWrite(ctx, func(ctx context.Context, tx *sql.Tx) error {
		local, err := m.local(ctx, tx, now)
		if err != nil {
			return err
		}
		stuck, next, err := stuckOperations(ctx, tx, now, m.recoveryAfter)
		if err != nil {
			return err
		}
		recoveryNext = next
		all := append([]finding{local, stuck, {kind: "unclean_restart", ok: true, resolveAfter: uncleanResolveAfter}}, findings...)
		// Reported issues are not re-observed here. Escalate them by age
		// before reconciliation selects due reminders.
		if err = escalateReportedIssues(ctx, tx, now); err != nil {
			return err
		}
		if err = reconcileFindings(ctx, tx, now, all); err != nil {
			return err
		}
		// A running or temporarily unavailable backup report can retain an open
		// warning without re-observing it. Escalate only issues still open.
		if _, err = tx.ExecContext(ctx, `UPDATE instance_health_issues SET severity='critical' WHERE state='open' AND severity='warning' AND kind IN ('backup_local','backup_offsite') AND first_seen_at<=?`, stamp(now.Add(-backupEscalate))); err != nil {
			return err
		}
		return pruneResolved(ctx, tx, now)
	})
	if err == nil {
		m.recoveryAfter = recoveryNext
	}
	return err
}

func escalateReportedIssues(ctx context.Context, tx *sql.Tx, now time.Time) error {
	_, err := tx.ExecContext(ctx, `UPDATE instance_health_issues SET severity='critical' WHERE state='open' AND severity='warning' AND kind IN ('wake_failed','wake_stuck','controller_fault') AND first_seen_at<=?`, stamp(now.Add(-reportEscalate)))
	return err
}

// reconcileStartupHealth commits state before the startup publication
// transaction. Boot may have had no unclean predecessor to reconcile.
func (m *Monitor) reconcileStartupHealth(ctx context.Context, now time.Time) error {
	return m.store.BackgroundWrite(ctx, func(ctx context.Context, tx *sql.Tx) error {
		if err := reconcileFindings(ctx, tx, now, []finding{{kind: "unclean_restart", ok: true, resolveAfter: uncleanResolveAfter}}); err != nil {
			return err
		}
		return escalateReportedIssues(ctx, tx, now)
	})
}

// deliverInbox commits a bounded due pass with the current roster. A failed
// fanout rolls back its messages and delivery markers without undoing detectors.
func (m *Monitor) deliverInbox(ctx context.Context, now time.Time, startup bool) error {
	return m.deliverInboxFor(ctx, now, startup, allDelivery)
}

func (m *Monitor) deliverInboxFor(ctx context.Context, now time.Time, startup bool, filter healthDelivery) error {
	ctx, cancel := context.WithTimeout(ctx, inboxNoticeTimeout)
	defer cancel()
	if startup {
		if err := m.reconcileStartupHealth(ctx, now); err != nil {
			return errors.Join(ErrScheduledInbox, err)
		}
	}
	return m.writeInboxFor(ctx, now, startup, filter)
}

func (m *Monitor) writeInbox(ctx context.Context, now time.Time, startup bool) error {
	return m.writeInboxFor(ctx, now, startup, allDelivery)
}

// acquireInbox serializes both durable delivery and in-memory cursor publication.
func (m *Monitor) acquireInbox(ctx context.Context) error {
	m.inboxOnce.Do(func() { m.inboxGate = make(chan struct{}, 1) })
	select {
	case m.inboxGate <- struct{}{}:
		if ctx.Err() == nil {
			return nil
		}
		<-m.inboxGate
	case <-ctx.Done():
	}
	return errors.Join(ErrScheduledInbox, ctx.Err(), context.Cause(ctx))
}

func (m *Monitor) writeInboxFor(ctx context.Context, now time.Time, startup bool, filter healthDelivery) error {
	if err := m.acquireInbox(ctx); err != nil {
		return err
	}
	defer func() { <-m.inboxGate }()
	var after, next string
	if !startup {
		after = m.inboxAfter[filter]
	}
	var isolated []error
	if err := m.store.BackgroundWrite(ctx, func(ctx context.Context, tx *sql.Tx) error {
		ops, err := readOperators(ctx, tx)
		if err != nil {
			return err
		}
		// Per-issue failures are reported only after successful sibling writes commit.
		deliveryNow := func() time.Time { return now }
		if filter == branchDelivery {
			deliveryNow = m.config.Now
		}
		return remindFor(ctx, tx, ops, deliveryNow, startup, filter, &isolated, after, &next)
	}); err != nil {
		return errors.Join(ErrScheduledInbox, err)
	}
	if !startup {
		m.inboxAfter[filter] = next
	}
	if len(isolated) != 0 {
		return errors.Join(ErrScheduledInbox, errors.Join(isolated...))
	}
	return nil
}

// backupFinding turns a backuphealth row into a finding. Unknown waits an
// hour before alerting so a stale reporter itself becomes an issue.
func (m *Monitor) backupFinding(f *finding, kind, subject string, row backuphealth.Row, now time.Time) {
	key := kind + ":" + subject
	m.mu.Lock()
	defer m.mu.Unlock()
	if row.State != "unknown" {
		delete(m.unknownSince, key)
	}
	detail := backupDetail(row, now)
	if kind == "backup_offsite" && row.Label != "" {
		detail = redact(row.Label) + ": " + detail
	}
	switch row.State {
	case "healthy", "unconfigured":
	case "running":
		f.keep[subject] = true
	case "failed", "overdue":
		f.problems = append(f.problems, observation{kind: kind, subject: subject, severity: "warning", escalate: backupEscalate, detail: detail})
	default:
		since, seen := m.unknownSince[key]
		if !seen {
			m.unknownSince[key], since = now, now
		}
		if now.Sub(since) > unknownGrace {
			f.problems = append(f.problems, observation{kind: kind, subject: subject, severity: "warning", escalate: backupEscalate, detail: detail + " Status has been unavailable for " + duration(now.Sub(since)) + "."})
		} else {
			f.keep[subject] = true
		}
	}
}

func backupDetail(row backuphealth.Row, now time.Time) string {
	detail := "State " + row.State
	if row.Reason != "" {
		detail += " (" + row.Reason + ")"
	}
	detail += "."
	if row.LastSuccessAt != "" {
		detail += " Last good copy " + ago(now, row.LastSuccessAt) + "."
	} else {
		detail += " No good copy recorded."
	}
	if row.LastAttemptAt != "" {
		detail += " Last attempt " + ago(now, row.LastAttemptAt) + "."
	}
	return detail
}

func (m *Monitor) local(ctx context.Context, tx *sql.Tx, now time.Time) (finding, error) {
	f := finding{kind: "backup_local", ok: true, keep: map[string]bool{}}
	row := backuphealth.Row{State: "unknown", Reason: "status_unavailable"}
	if m.config.LocalBackup != nil {
		record, err := m.config.LocalBackup(ctx, tx)
		if err == nil {
			row = backuphealth.Local(record, m.store.InstanceID(), now)
		} else if ctx.Err() != nil {
			return f, err
		}
	}
	m.backupFinding(&f, "backup_local", "", row, now)
	return f, nil
}

func (m *Monitor) offsite(now time.Time) finding {
	f := finding{kind: "backup_offsite", ok: true, keep: map[string]bool{}}
	if backuphealth.ValidateFiles(m.config.OffsiteFiles) != nil {
		return finding{kind: "backup_offsite"}
	}
	for _, path := range m.config.OffsiteFiles {
		row := backuphealth.Unknown()
		if mirror, err := backuphealth.ReadMirror(path); err == nil {
			row = backuphealth.Offsite(mirror, m.store.InstanceID(), now)
		}
		// A report's label can change or be duplicated. Hash the configured
		// path to retain identity without storing or publishing the path.
		source := sha256.Sum256([]byte(path))
		m.backupFinding(&f, "backup_offsite", fmt.Sprintf("report %x", source[:8]), row, now)
	}
	return f
}

// ago and duration give coarse plain wording, so a stored detail changes
// at most hourly and never shows a raw timestamp.
func ago(now time.Time, value string) string {
	if value == "" {
		return "never"
	}
	at := parse(value)
	if at.IsZero() {
		return "at an unknown time"
	}
	return duration(now.Sub(at)) + " ago"
}

func duration(d time.Duration) string {
	switch {
	case d < time.Hour:
		return "less than an hour"
	case d < 2*time.Hour:
		return "about an hour"
	case d < 48*time.Hour:
		return fmt.Sprintf("about %d hours", int(d/time.Hour))
	default:
		return fmt.Sprintf("%d days", int(d/(24*time.Hour)))
	}
}

func channelName(channel string) string {
	if channel == "cli" {
		return "CLI"
	}
	return "Hosted"
}

func (m *Monitor) disk() finding {
	f := finding{kind: "disk_low"}
	free, total, err := diskSpace(m.config.DataDir)
	if err != nil || total == 0 {
		return f
	}
	f.ok = true
	percent := float64(free) * 100 / float64(total)
	if percent < diskWarnPercent {
		severity := "warning"
		if percent < diskCriticalPercent {
			severity = "critical"
		}
		f.problems = append(f.problems, observation{kind: "disk_low", severity: severity, detail: fmt.Sprintf("Data volume has %.1f%% free (%d MiB of %d MiB).", percent, free>>20, total>>20)})
	}
	return f
}

func (m *Monitor) memory() finding {
	return m.memoryWithCgroup(daemonCgroupDir)
}

func (m *Monitor) memoryWithCgroup(resolve func() string) finding {
	dir := m.config.CgroupDir
	if dir == "" {
		dir = resolve()
	}
	f := finding{kind: "memory_high", keep: map[string]bool{}}
	var used, limit uint64
	var err error
	if dir != "" {
		used, limit, err = cgroupMemory(dir)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if dir != m.memoryDir {
		m.memoryDir, m.memoryHigh = dir, 0
	}
	if err != nil || limit == 0 {
		// A gap breaks the consecutive-sample streak, but an unevaluated
		// finding must leave any existing issue open.
		m.memoryHigh = 0
		return f
	}
	f.ok = true
	percent := float64(used) * 100 / float64(limit)
	if percent <= memoryWarnPercent {
		m.memoryHigh = 0
		return f
	}
	if m.memoryHigh < memoryWarnTicks {
		m.memoryHigh++
	}
	if m.memoryHigh >= memoryWarnTicks {
		f.problems = append(f.problems, observation{kind: "memory_high", severity: "warning", detail: fmt.Sprintf("Controller memory working set is %.0f%% of its limit (%d of %d MiB) for at least %d checks.", percent, used>>20, limit>>20, memoryWarnTicks)})
	} else {
		f.keep[""] = true
	}
	return f
}

// cgroupMemory estimates cgroup v2 pressure as usage minus clean file
// cache, active or inactive. Shared, dirty, and writeback pages stay counted.
// The kubelet's working set (usage minus only inactive file) counted
// SQLite's hot page cache as pressure: on 12 Dec 2026 it showed
// 1308 of 1536 MiB while the process held about 180 MiB of anonymous memory,
// and the kernel reclaims active file pages too before any OOM kill.
func cgroupMemory(dir string) (uint64, uint64, error) {
	read := func(name string) (string, error) {
		body, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil || len(body) > 64 {
			return "", errors.New("unavailable")
		}
		return strings.TrimSpace(string(body)), nil
	}
	return cgroupMemoryWithinStableLimit(func() (string, error) { return read("memory.max") }, func() (uint64, error) {
		return stableCgroupWorkingSet(func() (uint64, error) {
			current, err := read("memory.current")
			if err != nil {
				return 0, err
			}
			return strconv.ParseUint(current, 10, 64)
		}, func() (uint64, error) {
			return cgroupCleanFileCache(dir)
		})
	})
}

// Bracket the bounded working-set read without adding another retry budget.
func cgroupMemoryWithinStableLimit(maximumReading func() (string, error), workingSet func() (uint64, error)) (uint64, uint64, error) {
	maximum, err := maximumReading()
	if err != nil || maximum == "max" {
		return 0, 0, errors.New("unlimited")
	}
	return cgroupMemoryAtLimit(maximum, maximumReading, workingSet)
}

func cgroupMemoryAtLimit(maximum string, maximumReading func() (string, error), workingSet func() (uint64, error)) (uint64, uint64, error) {
	limit, err := strconv.ParseUint(maximum, 10, 64)
	if err != nil {
		return 0, 0, err
	}
	used, err := workingSet()
	if err != nil {
		return 0, 0, err
	}
	after, err := maximumReading()
	if err != nil || after != maximum {
		return 0, 0, errors.New("memory limit changed or became unavailable during collection")
	}
	return used, limit, nil
}

// The kernel publishes the live counters separately. Accept at most one
// base page of movement and use the smaller reading so a rising or falling
// counter cannot inflate the estimate. Larger changes get one fresh attempt.
func stableCgroupWorkingSet(current, cleanCache func() (uint64, error)) (uint64, error) {
	for range 2 {
		used, err := current()
		if err != nil {
			return 0, err
		}
		clean, err := cleanCache()
		if err != nil {
			return 0, err
		}
		after, err := current()
		if err != nil {
			return 0, err
		}
		low, high := min(used, after), max(used, after)
		if high-low > uint64(os.Getpagesize()) || clean > low {
			continue
		}
		return low - clean, nil
	}
	return 0, errors.New("memory sample changed during collection")
}

func cgroupCleanFileCache(dir string) (uint64, error) {
	stat, err := os.Open(filepath.Join(dir, "memory.stat"))
	if err != nil {
		return 0, errors.New("unavailable")
	}
	defer stat.Close()
	return cleanFileCache(stat)
}

func cleanFileCache(stat io.Reader) (uint64, error) {
	var file, shmem, dirty, writeback uint64
	scanner := bufio.NewScanner(stat)
	for lines := 0; scanner.Scan() && lines < 64; lines++ {
		name, value, _ := strings.Cut(scanner.Text(), " ")
		switch name {
		case "file", "shmem", "file_dirty", "file_writeback":
			if n, err := strconv.ParseUint(value, 10, 64); err == nil {
				switch name {
				case "file":
					file = n
				case "shmem":
					shmem = n
				case "file_dirty":
					dirty = n
				case "file_writeback":
					writeback = n
				}
			}
		}
	}
	if scanner.Err() != nil {
		return 0, errors.New("unavailable")
	}
	clean := file
	for _, retained := range [...]uint64{shmem, dirty, writeback} {
		clean -= min(clean, retained)
	}
	return clean, nil
}

// Review writers use UTC RFC3339Nano, with no fractional field for whole
// seconds and without trailing zeros otherwise. Pad to the receipt cutoff
// format before comparison, without rounding through SQLite date functions.
const fixedReviewTimestampSQL = `(substr(%[1]s,1,19)||'.'||substr(rtrim(substr(%[1]s,21),'Z')||'000000000',1,9)||'Z')`

// stuckOperations reads only the pending-state index and per-operation keys.
func stuckOperations(ctx context.Context, tx *sql.Tx, now time.Time, recoveryAfter string) (finding, string, error) {
	f := finding{kind: "stuck_review_operation", ok: true}
	cutoff := stamp(now.Add(-stuckAfter))
	inactive := `o.state IN ('preparing','posting','active','uncertain') AND ` +
		fmt.Sprintf(fixedReviewTimestampSQL, "o.updated_at") + `<?
 AND NOT EXISTS(SELECT 1 FROM review_execution_transitions t WHERE t.attempt_id=o.attempt_id AND ` +
		fmt.Sprintf(fixedReviewTimestampSQL, "t.created_at") + `>=?)`
	const tracked = `EXISTS(SELECT 1 FROM instance_health_issues i
 WHERE i.state='open' AND i.kind='stuck_review_operation' AND i.subject=o.id)`
	read := func(trackedFilter string, limit int) error {
		rows, err := tx.QueryContext(ctx, `SELECT o.id,o.pull_number,o.channel,o.state,o.updated_at FROM review_operations o INDEXED BY review_operations_pending
 WHERE `+inactive+` AND `+trackedFilter+` ORDER BY o.state,o.created_at,o.id LIMIT ?`, cutoff, cutoff, limit)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var id, channel, state, updated string
			var pull int64
			if err = rows.Scan(&id, &pull, &channel, &state, &updated); err != nil {
				return err
			}
			f.problems = append(f.problems, observation{kind: "stuck_review_operation", subject: id, severity: "warning", detail: fmt.Sprintf("Review operation for PR #%d (%s) is %s, with no recent operation update or attempt transition (last operation update: %s).", pull, channel, state, updated)})
		}
		return rows.Err()
	}
	// Discover untracked operations first without sorting all pending rows by
	// tracking status. Fill unused slots with tracked observations as before.
	if err := read("NOT "+tracked, stuckLimit); err != nil {
		return f, "", err
	}
	if remaining := stuckLimit - len(f.problems); remaining > 0 {
		if err := read(tracked, remaining); err != nil {
			return f, "", err
		}
	}
	// Select tracked recovery work before reconciliation can insert new
	// observations. Only an explicitly rechecked issue can be resolved.
	open, err := stuckRecoveryPage(ctx, tx, f.kind, recoveryAfter)
	if err != nil {
		return f, "", err
	}
	next := ""
	if len(open) == stuckRecoveryLimit {
		next = open[len(open)-1].Subject
	}
	f.recovered = make([]Issue, 0, len(open))
	for _, issue := range open {
		var stillStuck bool
		err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM review_operations o WHERE o.id=? AND `+inactive+`)`, issue.Subject, cutoff, cutoff).Scan(&stillStuck)
		if err != nil {
			return f, "", err
		}
		if !stillStuck {
			f.recovered = append(f.recovered, issue)
		}
	}
	return f, next, nil
}

// stuckRecoveryPage rotates through the open index rather than letting
// persistently stuck earlier subjects hide recovered later subjects.
func stuckRecoveryPage(ctx context.Context, tx *sql.Tx, kind, after string) ([]Issue, error) {
	rows, err := tx.QueryContext(ctx, `SELECT `+issueColumns+` FROM instance_health_issues
		WHERE state='open' AND kind=? AND subject>? ORDER BY subject LIMIT ?`, kind, after, stuckRecoveryLimit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var page []Issue
	for rows.Next() {
		issue, err := scanIssue(rows)
		if err != nil {
			return nil, err
		}
		page = append(page, issue)
	}
	return page, rows.Err()
}

// push sends due critical pushes and clear notices. A failed push leaves
// last_push_at unchanged so the next tick retries.
func (m *Monitor) push(ctx context.Context, now time.Time) error {
	return m.pushFor(ctx, now, allDelivery, false)
}

func (m *Monitor) pushFor(ctx context.Context, now time.Time, filter healthDelivery, clearOnly bool) error {
	// Keep selection, send, fallback, and recording in one local gate.
	// pushForExcept can recurse for fallback without reacquiring it.
	if !m.pushMu.TryLock() {
		// The in-flight pass owns delivery. The next poll can retry
		// anything it could not commit.
		return nil
	}
	defer m.pushMu.Unlock()
	return m.pushForExcept(ctx, now, filter, clearOnly, nil)
}

func (m *Monitor) pushForExcept(ctx context.Context, now time.Time, filter healthDelivery, clearOnly bool, attempted []string) error {
	if m.config.Pusher == nil {
		return nil
	}
	due := operatorIssue + filter.where() + ` AND (state='open' AND severity='critical' AND (last_push_at='' OR last_push_at<=?)
 OR state='resolved' AND last_push_at<>'' AND clear_pushed_at='' AND resolved_at>=?)`
	if clearOnly {
		due += ` AND state='resolved'`
	}
	// Only openings require a current watch. Clearances settle previously accepted pushes.
	openingProjects := map[string]string{}
	var unreadableOpeningRoster bool
	watchScope := func(ctx context.Context, tx *sql.Tx) (string, []any, error) {
		watches, unreadable, err := core.WatchedBranchRoster(ctx, tx)
		if err != nil {
			return "", nil, err
		}
		unreadableOpeningRoster = len(unreadable) > 0
		for _, watch := range watches {
			for _, branch := range watch.Branches {
				subject := branchHealthSubject(branchSubject(watch.ProjectID, branch))
				if prior, known := openingProjects[subject]; known && prior != watch.ProjectID {
					// A display-key collision cannot authorize either project.
					openingProjects[subject] = ""
				} else {
					openingProjects[subject] = watch.ProjectID
				}
			}
		}
		return ` AND (kind!='branch_ci_failed' OR state='resolved' OR subject IN (SELECT value FROM json_each(?)))`,
			[]any{watchedBranchHealthSubjects(watches)}, nil
	}
	const clearRetryWindow = 7 * 24 * time.Hour
	const pushPageSize = 20
	repeatCutoff := stamp(now.Add(-pushRepeatAfter))
	var clearCutoff string
	var pending []Issue
	normalRank := make(map[string]int, pushPageSize)
	var reservedClearanceID string
	m.mu.Lock()
	after := m.clearanceAfter
	normalAfter := m.normalPushAfter[filter]
	displacement := m.clearanceDisplacement[filter]
	displaced := false
	if clearOnly {
		after = m.clearOnlyAfter[filter]
	}
	m.mu.Unlock()
	watchReadFailed := false
	err := m.store.BackgroundWrite(ctx, func(ctx context.Context, tx *sql.Tx) error {
		scope := due
		args := []any{repeatCutoff, nil}
		if len(attempted) != 0 {
			scope += " AND id NOT IN (" + strings.TrimSuffix(strings.Repeat("?,", len(attempted)), ",") + ")"
			for _, id := range attempted {
				args = append(args, id)
			}
		}
		if !clearOnly && filter != nonBranchDelivery {
			watch, params, err := watchScope(ctx, tx)
			if err != nil {
				watchReadFailed = true
				return core.NormalizeStorageError(err)
			}
			scope += watch
			args = append(args, params...)
		}
		const lowerTier = `kind IN ('wake_failed','wake_stuck','controller_fault')`
		const previouslySent = `(last_push_at<>'')`
		const normalOrder = lowerTier + "," + previouslySent + ",last_push_at,id"
		order := normalOrder
		if !clearOnly && normalAfter.id != "" {
			// Seek and wrap within the same kind tier and delivery-history group.
			order = lowerTier + "," + previouslySent + ",CASE WHEN " + lowerTier + "=? AND " + previouslySent + "=? THEN (last_push_at,id)<=(?,?) ELSE 0 END,last_push_at,id"
			args = append(args, normalAfter.lowerPriority, normalAfter.previouslySent, normalAfter.lastPushAt, normalAfter.id)
		}
		if clearOnly {
			order = "resolved_at,id"
			if after.id != "" {
				// Seek forward, then wrap within the same bounded page.
				order = "(resolved_at,id)<=(?,?),resolved_at,id"
				args = append(args, after.resolvedAt, after.id)
			}
		}
		// Provider polling, the writer wait, or watch loading can expire a clearance.
		clearCutoff = stamp(m.config.Now().Add(-clearRetryWindow))
		args[1] = clearCutoff
		rows, err := tx.QueryContext(ctx, `SELECT `+issueColumns+` FROM instance_health_issues WHERE `+scope+
			" ORDER BY "+order+" LIMIT ?", append(args, pushPageSize)...)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			issue, err := scanIssue(rows)
			if err != nil {
				return err
			}
			if !clearOnly {
				normalRank[issue.ID] = len(pending) + 1
			}
			pending = append(pending, issue)
		}
		if err := errors.Join(rows.Err(), rows.Close()); err != nil {
			return err
		}
		if clearOnly || filter == nonBranchDelivery {
			return nil
		}
		// Even a short page gives the rotating branch clearance an early opportunity.
		const clearanceQuery = `SELECT ` + issueColumns + ` FROM instance_health_issues
 WHERE ` + operatorIssue + ` AND kind='branch_ci_failed' AND state='resolved'
 AND last_push_at<>'' AND clear_pushed_at='' AND resolved_at>=?`
		const clearanceOrder = ` ORDER BY resolved_at,id LIMIT 1`
		var clearance Issue
		err = sql.ErrNoRows
		if after.id != "" {
			clearance, err = scanIssue(tx.QueryRowContext(ctx, clearanceQuery+` AND (resolved_at,id)>(?,?)`+clearanceOrder, clearCutoff, after.resolvedAt, after.id))
		}
		if errors.Is(err, sql.ErrNoRows) {
			clearance, err = scanIssue(tx.QueryRowContext(ctx, clearanceQuery+clearanceOrder, clearCutoff))
		}
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		reservedClearanceID = clearance.ID
		replace := slices.IndexFunc(pending, func(issue Issue) bool { return issue.ID == clearance.ID })
		if replace < 0 {
			if len(pending) < pushPageSize {
				pending = append(pending, Issue{})
				replace = len(pending) - 1
			} else {
				// Do not displace the same delivery-history group on every pass.
				replace = len(pending) - 1 - int(displacement%uint64(len(pending)))
				displaced = true
			}
		}
		// Try the reserved clearance before openings can consume the budget.
		// Keep the reservation and never exceed the page limit.
		copy(pending[1:replace+1], pending[:replace])
		pending[0] = clearance
		// Already-selected branch clearances share the same live retry window.
		// Keep the reserved row first, then stably move other clearances ahead
		// of potentially slow openings. Neither membership nor cutoff changes.
		isClearance := func(issue Issue) bool {
			return issue.Kind == branchCIKind && issue.State == "resolved"
		}
		slices.SortStableFunc(pending[1:], func(a, b Issue) int {
			if isClearance(a) == isClearance(b) {
				return 0
			}
			if isClearance(a) {
				return -1
			}
			return 1
		})
		return nil
	})
	if err != nil {
		if clearOnly {
			return errors.Join(ErrBranchPushClearanceFallback, err)
		}
		if watchReadFailed && ctx.Err() == nil {
			return errors.Join(ErrBranchPushWatchRead, err, m.pushForExcept(ctx, now, filter, true, nil))
		}
		return err
	}
	if displaced {
		m.mu.Lock()
		m.clearanceDisplacement[filter]++
		m.mu.Unlock()
	}
	var failed error
	if unreadableOpeningRoster {
		failed = errors.Join(ErrBranchPushWatchRead, core.UnreadableWatchedBranchesError())
	}
	blockedWatchProjects := map[string]bool{}
	openingWatchFailed := false
	var attemptedClearances []string
	consumedRank := 0
	for _, queued := range pending {
		openingProject := openingProjects[queued.Subject]
		if blockedWatchProjects[openingProject] && queued.Kind == branchCIKind && queued.State == "open" {
			continue
		}
		var issue Issue
		watchReadFailed := false
		err := m.store.BackgroundWrite(ctx, func(ctx context.Context, tx *sql.Tx) error {
			itemClearCutoff := clearCutoff
			if queued.State == "resolved" {
				// An earlier push or writer wait can consume the remaining window.
				itemClearCutoff = stamp(m.config.Now().Add(-clearRetryWindow))
			}
			scope := due
			args := []any{queued.ID, queued.State, repeatCutoff, itemClearCutoff}
			if queued.Kind == branchCIKind && queued.State == "open" {
				project := openingProject
				if project == "" {
					return nil
				}
				var active bool
				if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM projects p WHERE p.id=?
 AND NOT EXISTS(SELECT 1 FROM project_archives a WHERE a.project_id=p.id))`, project).Scan(&active); err != nil {
					watchReadFailed = true
					return core.NormalizeStorageError(err)
				}
				if !active {
					return nil
				}
				watches, err := core.ReadWatchedBranches(ctx, tx, project)
				if err != nil {
					watchReadFailed = true
					return core.NormalizeStorageError(err)
				}
				if !slices.ContainsFunc(watches.Branches, func(branch string) bool {
					return branchHealthSubject(branchSubject(project, branch)) == queued.Subject
				}) {
					return nil
				}
				scope += ` AND subject=?`
				args = append(args, queued.Subject)
			}
			var err error
			issue, err = scanIssue(tx.QueryRowContext(ctx, `SELECT `+issueColumns+` FROM instance_health_issues
 WHERE id=? AND state=? AND `+scope, args...))
			if errors.Is(err, sql.ErrNoRows) {
				return nil
			}
			return err
		})
		if err != nil {
			if watchReadFailed && ctx.Err() == nil {
				failed = errors.Join(failed, ErrBranchPushWatchRead, err)
				openingWatchFailed = true
				blockedWatchProjects[openingProject] = true
				continue
			}
			if clearOnly {
				return errors.Join(failed, ErrBranchPushClearanceFallback, err)
			}
			return errors.Join(failed, err)
		}
		if issue.ID == "" {
			continue
		}
		title, priority, body := eventPushTitle("FireController critical: ", issue), "urgent", issue.Detail+" Issue "+issue.ID+" opened "+issue.FirstSeenAt+"."
		column := "last_push_at"
		if issue.State == "resolved" {
			if !clearOnly {
				attemptedClearances = append(attemptedClearances, issue.ID)
			}
			title, priority, body, column = eventPushTitle("FireController cleared: ", issue), "default", "Resolved "+issue.ResolvedAt+". Issue "+issue.ID+".", "clear_pushed_at"
		}
		if (clearOnly || issue.ID == reservedClearanceID) && ctx.Err() == nil {
			m.mu.Lock()
			cursor := &m.clearanceAfter
			if clearOnly {
				cursor = &m.clearOnlyAfter[filter]
			}
			cursor.resolvedAt, cursor.id = issue.ResolvedAt, issue.ID
			m.mu.Unlock()
		}
		// Clearance-first transport order must not rewind the normal SQL
		// seek. Reserved rows count only if originally on the normal page.
		if rank := normalRank[issue.ID]; len(normalRank) == pushPageSize && rank > consumedRank && ctx.Err() == nil {
			consumedRank = rank
			m.mu.Lock()
			cursor := &m.normalPushAfter[filter]
			cursor.lowerPriority = queued.Kind == "wake_failed" || queued.Kind == "wake_stuck" || queued.Kind == "controller_fault"
			cursor.previouslySent = queued.LastPushAt != ""
			cursor.lastPushAt, cursor.id = queued.LastPushAt, queued.ID
			m.mu.Unlock()
		}
		if err := m.config.Pusher.Send(ctx, title, priority, body); err != nil {
			failed = errors.Join(failed, ErrScheduledPush)
			continue
		}
		at := stamp(m.config.Now())
		// Finish bookkeeping for an already accepted push even if the tick is
		// shutting down. A storage failure can still lead to duplicate delivery.
		finalize, cancel := context.WithTimeout(context.WithoutCancel(ctx), pushTimeout)
		var receiptConstraint bool
		err = m.store.BackgroundWrite(finalize, func(ctx context.Context, tx *sql.Tx) error {
			_, err := tx.ExecContext(ctx, `UPDATE instance_health_issues SET `+column+`=? WHERE id=?`, at, issue.ID)
			// Classify the exact update error here, before BackgroundWrite
			// normalizes it. Other write and commit errors remain fatal.
			var sqlite interface{ Code() int }
			receiptConstraint = errors.As(err, &sqlite) && sqlite.Code()&0xff == 19 // SQLITE_CONSTRAINT
			return err
		})
		finalizeErr := finalize.Err()
		cancel()
		if err != nil {
			failed = errors.Join(failed, err)
			if issue.Kind == branchCIKind {
				failed = errors.Join(failed, ErrBranchPushReceipt)
			}
			if receiptConstraint && finalizeErr == nil && ctx.Err() == nil {
				// This send was accepted but its receipt did not persist.
				// Keep the failure and let other entries proceed. The same
				// clearance is excluded from fallback by attemptedClearances;
				// a later pass can still retry an unrecorded receipt.
				continue
			}
			return failed
		}
	}
	if openingWatchFailed && !clearOnly && ctx.Err() == nil {
		// Openings may have filled the original page. Give still-due
		// clearances one bounded pass without consulting the watch roster.
		failed = errors.Join(failed, m.pushForExcept(ctx, now, filter, true, attemptedClearances))
	}
	return failed
}

// Reserve title space for the exact episode ID before shortening display text.
func eventPushTitle(prefix string, issue Issue) string {
	suffix := " (" + issue.ID + ")"
	return prefix + short(issue.Name(), max(0, pushTitleLimit-len(prefix)-len(suffix))) + suffix
}

// TestPush attempts one test notice per minute of daemon process lifetime.
func (m *Monitor) TestPush(ctx context.Context) error {
	if m == nil || m.config.Pusher == nil {
		return core.Fail("health_push_unconfigured", "No health push topic is configured on this instance.", 409)
	}
	m.mu.Lock()
	if now := time.Now(); now.Sub(m.lastTestPush) < time.Minute {
		m.mu.Unlock()
		return core.Fail("rate_limited", "A test push was attempted within the last minute. Retry one minute after the previous attempt.", 429)
	} else {
		m.lastTestPush = now
	}
	m.mu.Unlock()
	if err := m.config.Pusher.Send(ctx, "FireController test alert", "default", "Test push from FireController instance health. No action needed."); err != nil {
		return core.Fail("health_push_failed", "The test push could not be delivered.", 502)
	}
	return nil
}
