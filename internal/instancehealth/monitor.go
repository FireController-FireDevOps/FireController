package instancehealth

import (
	"bufio"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/FireController-FireDevOps/FireController/internal/reviewprovider"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/backuphealth"
	"github.com/FireController-FireDevOps/FireController/internal/core"
	"github.com/FireController-FireDevOps/FireController/internal/inbox"
	"github.com/FireController-FireDevOps/FireController/internal/opvars"
	"github.com/FireController-FireDevOps/FireController/internal/reviewexec"
	"github.com/FireController-FireDevOps/FireController/internal/reviews"
	"github.com/FireController-FireDevOps/FireController/internal/settingsmodel"
)

const (
	Tick           = 5 * time.Minute
	unknownGrace   = time.Hour
	backupEscalate = 24 * time.Hour
	stuckAfter     = 2 * time.Hour
	// A triggered Hosted review normally publishes in minutes. Its observer
	// keeps checking, so an unpublished one would otherwise wait the full
	// stuckAfter unnoticed (FireMUD #3544, 11 Dec).
	hostedActiveStuckAfter = time.Hour
	// stuckLimit is shared by the seven states stuckDiscoveryPage reads, at
	// least eight reviews each per check.
	stuckLimit = 58
	// An unread Hosted review is a controller fault the PR's owner cannot
	// fix, so it is reported to the operators on the next check and pushed once its issue has been open
	// unreadEscalate.
	unreadAfter    = 0
	unreadEscalate = 3 * time.Hour
	// A finished Hosted review still being re-read as "import failed" is the
	// same fault before its request ends. Late comments arrive within seconds
	// to a few minutes, so this wait covers them (FireMUD #3597, 22 Dec 2026).
	importBlockedAfter = 5 * time.Minute
	// A review lane left on a fault stop (not a normal wait) is reported once
	// it has stayed the PR lane's newest operation this long; stops older
	// than faultStopMaxAge are history, not news.
	faultStopAfter  = 15 * time.Minute
	faultStopMaxAge = 3 * 24 * time.Hour
	// Kubernetes starts deleting unused images, a staged release among them, at
	// 20% free, and an offsite batch needs about as much. Warn before both.
	diskWarnPercent     = 25
	diskCriticalPercent = 15
	memoryWarnPercent   = 85
	memoryWarnTicks     = 3
	memoryClearTicks    = 2
	restoreProofMaxAge  = 8 * 24 * time.Hour
	reportEscalate      = 24 * time.Hour
	// A lane decision older than this means the lane stopped scanning.
	blockedLaneFresh = 30 * time.Minute
)

// Config selects the facts the monitor reads. Paths are operator files; the
// monitor never lists directories or contacts storage providers.
type Config struct {
	DataDir          string
	OffsiteFiles     []string
	RestoreProofFile string
	DeployWaitFile   string
	KeyCopyFile      string
	CgroupDir        string
	LocalBackup      func(context.Context, *sql.Tx) (backuphealth.LocalRecord, error)
	Pusher           *Pusher
	Alive            *Alive
	// BranchCI returns the CI reader for a project's watched branches, or
	// nil when the project has none; nil disables the branch CI check.
	BranchCI func(context.Context, string) BranchCIReader
	// UnreadableRecords diagnoses damaged review records, and which of the
	// open issues' subjects are clean again; nil leaves them alone.
	UnreadableRecords func(context.Context, []string) (reviewexec.UnreadableReport, error)
	// RefusedWebhooks is the number of GitHub deliveries refused for good
	// since start; nil when no webhook is configured.
	RefusedWebhooks func() uint64
	Report          func(error)
	Now             func() time.Time
}

// Monitor runs the periodic health detectors on one goroutine.
type Monitor struct {
	quietProject   string
	started        time.Time
	store          *core.Store
	config         Config
	openCgroupFile func(string) (io.ReadCloser, error)
	mirrorReads    *backuphealth.Reads[backuphealth.Mirror]
	keyCopyReads   *backuphealth.Reads[backuphealth.KeyCopy]
	proofReads     *backuphealth.Reads[backuphealth.RestoreProof]
	waitReads      *backuphealth.Reads[backuphealth.DeployWait]

	// Only the Run goroutine uses these two.
	checked   bool // the current round recorded its results
	aliveTold bool

	mu           sync.Mutex
	unknownSince map[string]time.Time
	// noCoordinator holds when each project was first seen without one.
	// Guarded by stuckCheckMu.
	noCoordinator        map[string]time.Time
	memoryHigh           int
	memoryLow            int
	cpuLast              cpuSample
	cpuHigh              int
	cpuLow               int
	refusedLast          uint64
	refusedSeen          bool
	refusedHigh          int
	refusedLow           int
	webhookLast          uint64
	webhookQuiet         int
	lastTestPush         time.Time
	branchClearanceAfter struct{ at, id string }
	branchAttempts       map[branchAttempt]reviewprovider.ActionsAttempt // from the last pass
	branchCooldown       map[BranchCIReader]time.Time
	normalPushAfter      string // process-local progress past held normal notices
	reviewIdleCursor     reviewIdleCursor
	issueAfter           map[string]string
	stuckCheckMu         sync.Mutex
	stuckAfterCursor     stuckDiscoveryCursor
}

func New(store *core.Store, config Config) *Monitor {
	if config.Now == nil {
		config.Now = time.Now
	}
	if config.CgroupDir == "" {
		config.CgroupDir = defaultCgroupDir
	}
	if config.Report == nil {
		config.Report = func(error) {}
	}
	config.OffsiteFiles = append([]string(nil), config.OffsiteFiles...)
	return &Monitor{
		store: store, config: config, started: config.Now().UTC(), unknownSince: map[string]time.Time{},
		mirrorReads: backuphealth.NewReads(backuphealth.ReadMirror), keyCopyReads: backuphealth.NewReads(backuphealth.ReadKeyCopy),
		proofReads: backuphealth.NewReads(backuphealth.ReadRestoreProof), waitReads: backuphealth.NewReads(backuphealth.ReadDeployWait),
	}
}

// Run checks once at start and then every Tick until ctx ends.
func (m *Monitor) Run(ctx context.Context) <-chan struct{} {
	done := make(chan struct{})
	go func() {
		defer close(done)
		timer := time.NewTimer(30 * time.Second)
		defer timer.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-timer.C:
			}
			m.checked = false
			if err := m.Check(ctx); err != nil && ctx.Err() == nil {
				m.config.Report(err)
			}
			m.reportAlive(ctx)
			timer.Reset(Tick)
		}
	}()
	return done
}

// reportAlive tells the outside monitor only after a full round of checks, so
// a controller that serves pages while its checks are stuck falls silent too.
func (m *Monitor) reportAlive(ctx context.Context) {
	if m.config.Alive == nil || !m.checked {
		return
	}
	err := m.config.Alive.Ping(ctx)
	if ctx.Err() != nil {
		return
	}
	if err != nil {
		m.aliveTold = false
		m.config.Report(err)
	} else if !m.aliveTold {
		m.aliveTold = true
		slog.Info("Outside monitor told that the controller is alive")
	}
}

// Check runs every detector once, records the result and sends due pushes.
func (m *Monitor) Check(ctx context.Context) error {
	m.mu.Lock()
	scan := newIssueScan(m.issueAfter)
	m.mu.Unlock()
	now := m.config.Now().UTC()
	limits := readThresholds(ctx, m.store)
	findings := []finding{m.offsite(ctx, now), m.disk(limits), m.memory(limits), m.overload(now), githubLimit(now, reviewprovider.GitHubCoreLimit), ciReadFailures(now, reviewprovider.CIReadFaults)}
	if m.config.RestoreProofFile != "" {
		findings = append(findings, m.restoreProof(ctx, now, limits))
	}
	if m.config.DeployWaitFile != "" {
		findings = append(findings, m.deployWait(ctx, now))
	}
	if m.config.BranchCI != nil {
		findings = append(findings, m.branchCI(ctx, scan))
	}
	// The owner-idle scan reads stored review results for many PRs. Do it in
	// a read snapshot so the single writer is held only for reconciliation.
	// Only this monitor writes owner-idle issues, so the snapshot's open set
	// stays current until the write below.
	idle := finding{kind: reviewIdleKind}
	if err := m.store.BackgroundRead(ctx, func(ctx context.Context, tx *sql.Tx) error {
		idle = finding{kind: reviewIdleKind}
		return m.collectReviewIdle(ctx, tx, now, &idle, scan)
	}); err != nil {
		return err
	}
	chat := finding{kind: chatLimitKind}
	if err := m.store.BackgroundRead(ctx, func(ctx context.Context, tx *sql.Tx) (err error) {
		chat, err = chatLimits(ctx, tx, now)
		return err
	}); err != nil {
		return err
	}
	findings = append(findings, chat)
	if m.config.UnreadableRecords != nil {
		damaged, err := m.unreadableRecords(ctx, scan)
		if err != nil {
			return err
		}
		findings = append(findings, damaged)
	}
	passed := finding{kind: ciPassedKind}
	if err := m.store.BackgroundRead(ctx, func(ctx context.Context, tx *sql.Tx) (err error) {
		passed, err = ciPasses(ctx, tx, now)
		return err
	}); err != nil {
		return err
	}
	findings = append(findings, passed)
	partly := []string{}
	if err := m.store.BackgroundRead(ctx, func(ctx context.Context, tx *sql.Tx) (err error) {
		partly, err = partlyReadReviews(ctx, tx, now)
		return err
	}); err != nil {
		return err
	}
	m.stuckCheckMu.Lock()
	nextStuckAfter := m.stuckAfterCursor
	err := m.store.BackgroundWrite(ctx, func(ctx context.Context, tx *sql.Tx) error {
		local, err := m.local(ctx, tx, now)
		if err != nil {
			return err
		}
		candidates, next, err := stuckDiscoveryPage(ctx, tx, now, limits, m.stuckAfterCursor)
		if err != nil {
			return err
		}
		nextStuckAfter = next
		stuck, err := stuckOperations(ctx, tx, now, limits, candidates, partly)
		if err != nil {
			return err
		}
		blocked, err := blockedReviews(ctx, tx, now)
		if err != nil {
			return err
		}
		blocked.problems = append(blocked.problems, idle.problems...)
		if len(idle.keep) > 0 && blocked.keep == nil {
			blocked.keep = map[string]bool{}
		}
		for subject := range idle.keep {
			blocked.keep[subject] = true
		}
		quiet, err := m.quietComputers(ctx, tx, now)
		if err != nil {
			return err
		}
		contacts, err := m.missingCoordinators(ctx, tx, now)
		if err != nil {
			return err
		}
		all := append([]finding{local, stuck, blocked, quiet, contacts, {kind: "unclean_restart", ok: true, resolveAfter: uncleanResolveAfter}}, findings...)
		jobAttention, err := m.findJobAttention(ctx, tx, now, scan)
		if err != nil {
			return err
		}
		all = append(all, jobAttention...)
		if err = scan.reconcile(ctx, tx, now, all); err != nil {
			return err
		}
		// Reported issues are not re-observed here; escalate them by age.
		if _, err = tx.ExecContext(ctx, `UPDATE instance_health_issues SET severity='critical' WHERE state='open' AND severity='warning' AND kind IN ('wake_failed','wake_stuck','controller_fault') AND first_seen_at<=?`, stamp(now.Add(-reportEscalate))); err != nil {
			return err
		}
		// A crash loop is critical while it lasts, not for the day its record
		// stays open.
		if _, err = tx.ExecContext(ctx, `UPDATE instance_health_issues SET severity='warning' WHERE state='open' AND severity='critical' AND kind='unclean_restart' AND last_seen_at<=?`, stamp(now.Add(-crashLoopWindow))); err != nil {
			return err
		}
		return pruneResolved(ctx, tx, now)
	})
	if err == nil {
		m.stuckAfterCursor = nextStuckAfter
		m.mu.Lock()
		m.issueAfter = scan.after
		m.mu.Unlock()
	}
	m.stuckCheckMu.Unlock()
	if err != nil {
		return err
	}
	m.checked = true
	pushErr := errors.Join(m.push(ctx, now), inbox.RemindReviews(ctx, m.store, now), reviews.NotifyStackBreaks(ctx, m.store, now))
	for _, f := range findings {
		if f.branches != nil && f.branches.noticeErr != nil {
			pushErr = errors.Join(pushErr, f.branches.noticeErr)
		}
	}
	return pushErr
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
	switch row.State {
	case "healthy", "unconfigured":
	case "running":
		// Starting another attempt is not a recovery. It must not clear a failed
		// or overdue copy; only its outcome can.
		f.keep[subject] = true
	case "failed", "overdue":
		f.problems = append(f.problems, observation{kind: kind, subject: subject, severity: "warning", escalate: backupEscalate, detail: backupDetail(row, now)})
	default:
		since, seen := m.unknownSince[key]
		if !seen {
			m.unknownSince[key], since = now, now
		}
		if now.Sub(since) > unknownGrace {
			f.problems = append(f.problems, observation{kind: kind, subject: subject, severity: "warning", escalate: backupEscalate, detail: backupDetail(row, now) + " Status has been unavailable for " + duration(now.Sub(since)) + "."})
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

func (m *Monitor) offsite(ctx context.Context, now time.Time) finding {
	f := finding{kind: "backup_offsite", ok: true, keep: map[string]bool{}}
	if ctx.Err() != nil || backuphealth.ValidateFiles(m.config.OffsiteFiles) != nil {
		return finding{kind: "backup_offsite"}
	}
	readCtx, cancel := context.WithTimeout(ctx, backuphealth.ReadBudget)
	defer cancel()
	reads := make([]*backuphealth.Read[backuphealth.Mirror], 0, len(m.config.OffsiteFiles))
	for _, path := range m.config.OffsiteFiles {
		reads = append(reads, m.mirrorReads.Start(path))
	}
	verified := make(map[string]bool, len(reads))
	complete := true
	for i, read := range reads {
		row := backuphealth.Unknown()
		subject := "report " + strconv.Itoa(i+1)
		if mirror, err := read.Wait(readCtx); err == nil {
			row = backuphealth.Offsite(mirror, m.store.InstanceID(), now)
		}
		if row.Reason == "report_unavailable" {
			complete = false
		} else {
			subject = row.Label
			verified[subject] = true
		}
		m.backupFinding(&f, "backup_offsite", subject, row, now)
	}
	if m.keyCopy(readCtx, &f, now) {
		verified[keyCopySubject] = true
	}
	if !complete {
		// An unreadable report has no verified destination label. Its
		// positional fallback must not clear an unseen named issue.
		f.resolveOnly = verified
	}
	return f
}

const (
	keyCopySubject = "backup key copy"
	// The copy ends every hourly batch that succeeds. The backups themselves
	// alert long before this when batches stop or fail.
	keyCopyOverdue = 13 * time.Hour
)

// keyCopy reports the host job that keeps the backup key, restore note and
// set-up files beside the offsite copies, when it failed or stopped running.
// It returns whether there is a current result; without the job there is none.
func (m *Monitor) keyCopy(ctx context.Context, f *finding, now time.Time) bool {
	if m.config.KeyCopyFile == "" {
		return false
	}
	check, err := m.keyCopyReads.Start(m.config.KeyCopyFile).Wait(ctx)
	if unfinished(err) {
		f.keep[keyCopySubject] = true
		return false
	}
	observed := parse(check.ObservedAt)
	if err != nil || observed.IsZero() || observed.After(now) {
		return false
	}
	detail := ""
	if check.FailingSince != "" {
		detail = "The copy of the backup key, restore note and set-up files failed (" + check.Problem + ")."
	} else if now.Sub(observed) > keyCopyOverdue {
		detail = "The copy of the backup key, restore note and set-up files last ran " + duration(now.Sub(observed)) + " ago; it should follow every hourly offsite backup."
	}
	if detail != "" {
		f.problems = append(f.problems, observation{kind: f.kind, subject: keyCopySubject, severity: "warning", escalate: backupEscalate,
			detail: detail + " The backups themselves are separate. On the host: journalctl -u firecontroller-offsite-batch.service -n 50"})
	}
	return true
}

// unfinished reports a read that outlasted its budget. It says nothing about
// the file, so it neither opens nor clears an issue. The offsite reports share
// the disk, and staying unreadable for an hour alerts there.
func unfinished(err error) bool {
	return errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled)
}

func (m *Monitor) restoreProof(ctx context.Context, now time.Time, limits thresholds) finding {
	readCtx, cancel := context.WithTimeout(ctx, backuphealth.ReadBudget)
	defer cancel()
	proof, err := m.proofReads.Start(m.config.RestoreProofFile).Wait(readCtx)
	if unfinished(err) {
		return finding{kind: "restore_proof"}
	}
	f := finding{kind: "restore_proof", ok: true, keep: map[string]bool{}}
	if err != nil || proof.InstanceID != m.store.InstanceID() {
		f.problems = append(f.problems, observation{kind: "restore_proof", severity: "warning", detail: "No restore proof result is available for this instance; run firecontroller-restore-proof.service on the host."})
		return f
	}
	if proof.State == "failed" {
		f.problems = append(f.problems, observation{kind: "restore_proof", severity: "critical", detail: fmt.Sprintf("The last restore proof, %s, failed (%s). Last success %s.", ago(now, proof.LastAttemptAt), proof.Reason, ago(now, proof.LastSuccessAt))})
		return f
	}
	// A new attempt says nothing yet about the one that failed before it.
	f.keep[""] = proof.State == "running"
	if success := parse(proof.LastSuccessAt); success.IsZero() || now.Sub(success) > limits.restoreProofMaxAge {
		f.problems = append(f.problems, observation{kind: "restore_proof", severity: "warning", detail: fmt.Sprintf("Restore proof is overdue: no success for more than %d days (last success %s).", int(limits.restoreProofMaxAge/(24*time.Hour)), ago(now, proof.LastSuccessAt))})
	}
	return f
}

var deployHolderUnit = regexp.MustCompile(`^firecontroller-[a-z0-9-]{1,90}\.service$`)

func (m *Monitor) deployWait(ctx context.Context, now time.Time) finding {
	readCtx, cancel := context.WithTimeout(ctx, backuphealth.ReadBudget)
	defer cancel()
	wait, err := m.waitReads.Start(m.config.DeployWaitFile).Wait(readCtx)
	if unfinished(err) {
		return finding{kind: "deploy_wait"}
	}
	f := finding{kind: "deploy_wait", ok: true}
	observed := parse(wait.ObservedAt)
	if err != nil || wait.Version != 1 || wait.InstanceID != m.store.InstanceID() || wait.WaitSeconds < 45*60 ||
		observed.IsZero() || observed.After(now) || now.Sub(observed) > 3*time.Minute {
		return f
	}
	var lease string
	switch wait.Lease {
	case "helper-generation":
		lease = "helper-generation lease"
	case "backup-phase":
		lease = "backup phase lock"
	default:
		return f
	}
	holder := "holder could not be identified"
	if wait.PID > 0 {
		holder = fmt.Sprintf("PID %d", wait.PID)
		if deployHolderUnit.MatchString(wait.Unit) {
			holder = wait.Unit + " (" + holder + ")"
		}
	}
	f.problems = append(f.problems, observation{kind: f.kind, severity: "warning",
		detail: fmt.Sprintf("A deploy has waited at least 45 minutes for custody. Waiting for the %s, %s.", lease, holder)})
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
	if at.After(now) {
		return "at a time ahead of the controller clock"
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

func (m *Monitor) disk(limits thresholds) finding {
	f := finding{kind: "disk_low"}
	free, total, err := diskSpace(m.config.DataDir)
	if err != nil || total == 0 {
		return f
	}
	f.ok = true
	percent := float64(free) * 100 / float64(total)
	if percent < float64(limits.diskWarn) {
		severity := "warning"
		if percent < float64(limits.diskCritical) {
			severity = "critical"
		}
		f.problems = append(f.problems, observation{kind: "disk_low", severity: severity, detail: fmt.Sprintf("Data volume has %.1f%% free (%d MiB of %d MiB).", percent, free>>20, total>>20)})
	}
	return f
}

func (m *Monitor) memory(limits thresholds) finding {
	var used, limit uint64
	var err error
	if m.config.CgroupDir == defaultCgroupDir {
		used, limit, err = visibleCgroupMemory(m.openCgroupFile)
	} else {
		used, limit, err = cgroupMemoryWithOpen(m.config.CgroupDir, m.openCgroupFile)
	}
	if errors.Is(err, errIncoherentCgroupMemory) {
		// No observation: retain both streaks and leave the warning unevaluated.
		return finding{kind: "memory_high"}
	}
	return m.memoryEstimate(limits, used, limit, err == nil)
}

func (m *Monitor) memoryEstimate(limits thresholds, used, limit uint64, available bool) finding {
	f := finding{kind: "memory_high", keep: map[string]bool{}}
	m.mu.Lock()
	defer m.mu.Unlock()
	if !available || limit == 0 {
		m.memoryLow = 0
		return f
	}
	f.ok = true
	percent := float64(used) * 100 / float64(limit)
	if percent <= float64(limits.memoryWarn) {
		m.memoryHigh = 0
		if m.memoryLow < memoryClearTicks {
			m.memoryLow++
		}
		if m.memoryLow < memoryClearTicks {
			f.keep[""] = true
		}
		return f
	}
	m.memoryLow = 0
	m.memoryHigh++
	if m.memoryHigh >= memoryWarnTicks {
		f.problems = append(f.problems, observation{kind: "memory_high", severity: "warning", detail: fmt.Sprintf("Memory working set is %.0f%% of a cgroup limit (%d of %d MiB) for %d checks.", percent, used>>20, limit>>20, m.memoryHigh)})
	} else {
		f.keep[""] = true
	}
	return f
}

// cgroupMemory reads the cgroup v2 memory the kernel cannot reclaim: usage
// minus clean file cache, active or inactive. Shared, dirty and writeback
// pages remain charged. The kubelet's working set (usage minus only inactive
// file) counted SQLite's hot page cache as pressure: on 12 Dec 2026 it showed
// 1308 of 1536 MiB while the process held about 180 MiB of anonymous memory,
// and the kernel reclaims active file pages too before any OOM kill.
func cgroupMemoryWithOpen(dir string, open func(string) (io.ReadCloser, error)) (uint64, uint64, error) {
	if open == nil {
		open = func(path string) (io.ReadCloser, error) { return os.Open(path) }
	}
	read := func(name string) (string, error) {
		f, err := open(filepath.Join(dir, name))
		if err != nil {
			return "", err
		}
		defer f.Close()
		body, err := io.ReadAll(io.LimitReader(f, 65))
		if err != nil || len(body) > 64 {
			return "", errors.New("unavailable")
		}
		return strings.TrimSpace(string(body)), nil
	}
	maximum, err := read("memory.max")
	if errors.Is(err, os.ErrNotExist) {
		return 0, 0, errMissingCgroupMax
	}
	if err != nil {
		return 0, 0, err
	}
	if maximum == "max" {
		return 0, 0, errUnlimitedCgroupMemory
	}
	limit, err := strconv.ParseUint(maximum, 10, 64)
	if err != nil {
		return 0, 0, err
	}
	// Stable limit and a bounded bracket keep an unrelated live read from
	// being compared to a stale cap. Retain the newer canonical conservative
	// estimate: missing optional statistics are not a low-pressure observation.
	for range 2 {
		current, err := read("memory.current")
		if err != nil {
			return 0, 0, err
		}
		used, err := strconv.ParseUint(current, 10, 64)
		if err != nil {
			return 0, 0, err
		}
		if stat, err := open(filepath.Join(dir, "memory.stat")); err == nil {
			cache := cleanCgroupFileCache(stat)
			stat.Close()
			if cache > used {
				return 0, 0, errIncoherentCgroupMemory
			}
			if cache > 0 {
				after, err := read("memory.current")
				if err != nil {
					return 0, 0, errIncoherentCgroupMemory
				}
				later, err := strconv.ParseUint(after, 10, 64)
				if err != nil {
					return 0, 0, errIncoherentCgroupMemory
				}
				low, high := min(used, later), max(used, later)
				if high-low > uint64(os.Getpagesize()) {
					continue // One wholly fresh attempt, no unbounded retry.
				}
				if cache > low {
					return 0, 0, errIncoherentCgroupMemory
				}
				// Preserve the canonical conservative larger reading.
				used = high - cache
			}
		}
		after, err := read("memory.max")
		if err != nil || after != maximum {
			return 0, 0, errIncoherentCgroupMemory
		}
		return used, limit, nil
	}
	return 0, 0, errIncoherentCgroupMemory
}

// A partial or malformed stat cannot prove reclaimability. Missing dirty and
// writeback fields outside the ordinary Linux interface are treated as zero;
// malformed values are not subtracted.
func cleanCgroupFileCache(stat io.Reader) uint64 {
	var file, shmem, dirty, writeback uint64
	var haveFile, haveShmem bool
	scanner := bufio.NewScanner(stat)
	for lines := 0; scanner.Scan() && lines < 64; lines++ {
		name, value, _ := strings.Cut(scanner.Text(), " ")
		switch name {
		case "file", "shmem", "file_dirty", "file_writeback":
			n, err := strconv.ParseUint(value, 10, 64)
			if err != nil {
				return 0
			}
			switch name {
			case "file":
				file, haveFile = n, true
			case "shmem":
				shmem, haveShmem = n, true
			case "file_dirty":
				dirty = n
			case "file_writeback":
				writeback = n
			}
		}
	}
	if scanner.Err() != nil || !haveFile || !haveShmem {
		return 0
	}
	clean := file
	for _, retained := range [...]uint64{shmem, dirty, writeback} {
		clean -= min(clean, retained)
	}
	return clean
}

var errIncoherentCgroupMemory = errors.New("incoherent cgroup memory sample")

type stuckDiscoveryCursor [7]struct{ created, id string }

const stuckDiscoverySeek = `SELECT id,created_at FROM review_operations INDEXED BY review_operations_pending
 WHERE state=? AND (created_at,id)>(?,?) AND updated_at<?
 AND (state NOT IN ('failed','held','cancelled') OR (updated_at>=? AND updated_at<? AND (state<>'cancelled' OR reason IN ('supervisor_stopping','supervisor_interrupted')))
  OR (state='failed' AND channel='hosted' AND reason='` + reviewexec.HostedFinishedIncompleteReason + `'))
 ORDER BY created_at,id LIMIT ?`

// Split the bounded discovery allowance across indexed states.
func stuckDiscoveryPage(ctx context.Context, tx *sql.Tx, now time.Time, limits thresholds, after stuckDiscoveryCursor) (string, stuckDiscoveryCursor, error) {
	states := [...]string{"active", "preparing", "posting", "uncertain", "failed", "held", "cancelled"}
	ids := make([]string, 0, stuckLimit)
	next := after
	for i, state := range states {
		limit := stuckLimit / len(states)
		if i < stuckLimit%len(states) {
			limit++
		}
		cutoff := now.Add(-min(limits.stuck, limits.hostedStuck))
		switch state {
		case "failed", "held", "cancelled":
			cutoff = now
		case "uncertain":
			cutoff = now.Add(-min(limits.stuck, limits.hostedStuck, importBlockedAfter))
		}
		rows, err := tx.QueryContext(ctx, stuckDiscoverySeek, state, after[i].created, after[i].id, stamp(cutoff), stamp(now.Add(-faultStopMaxAge)), stamp(now.Add(-faultStopAfter)), limit)
		if err != nil {
			return "", after, err
		}
		var n int
		for rows.Next() {
			if err = rows.Scan(&next[i].id, &next[i].created); err != nil {
				rows.Close()
				return "", after, err
			}
			ids = append(ids, next[i].id)
			n++
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			return "", after, err
		}
		if n < limit {
			next[i] = struct{ created, id string }{}
		}
	}
	data, err := json.Marshal(ids)
	return string(data), next, err
}

// Recheck all currently open subjects by exact ID independently of discovery position.
const stuckOperationSource = `WITH candidates(id) AS MATERIALIZED (
 SELECT value FROM json_each(?)
 UNION
 SELECT subject FROM instance_health_issues WHERE kind='stuck_review_operation' AND state='open'
) SELECT `
const stuckOperationFrom = ` FROM candidates c CROSS JOIN review_operations o ON o.id=c.id JOIN projects p ON p.id=o.project_id`

// partlyReadReviews lists recent completed Hosted reviews on open PRs that may
// have findings FireController could not read. It parses stored results, so it
// runs outside the write transaction; stuckOperations rechecks each by ID.
func partlyReadReviews(ctx context.Context, tx *sql.Tx, now time.Time) ([]string, error) {
	rows, err := tx.QueryContext(ctx, `SELECT o.id FROM review_operations o
 WHERE o.channel='hosted' AND o.state='completed' AND o.updated_at>=? AND NOT `+reviewexec.HostedPullClosedSQL("o")+` AND `+reviewexec.HostedPartlyReadSQL+`
 ORDER BY o.updated_at DESC,o.id LIMIT ?`, stamp(now.Add(-faultStopMaxAge)), stuckLimit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	ids := []string{}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

// stuckOperations rechecks indexed candidate and open-operation IDs.
func stuckOperations(ctx context.Context, tx *sql.Tx, now time.Time, limits thresholds, candidates string, partly []string) (finding, error) {
	f := finding{kind: "stuck_review_operation", ok: true}
	// Keep the indexed prefilter broad enough for either independently
	// configured bound; enforce the exact lane/state bound on each candidate.
	cutoff := now.Add(-min(limits.stuck, limits.hostedStuck))
	hosted, general := stamp(now.Add(-limits.hostedStuck)), stamp(now.Add(-limits.stuck))
	// Reported below as an import fault, sooner and whatever its check run says.
	importBlocked := `o.channel='hosted' AND o.state='uncertain' AND o.reason='hosted_finished_inventory_unproven' AND NOT ` + reviewexec.HostedPullClosedSQL("o")
	// A fresh check can start late on an older request. Use the provider's
	// start, never the poll time. Without a start, cap the grace at the
	// general operation limit. Current evidence always has a start.
	const laneCutoff = `CASE WHEN o.channel='hosted' AND o.state IN ('active','uncertain') THEN ? ELSE ? END`
	rows, err := tx.QueryContext(ctx, stuckOperationSource+`o.id,p.name,o.pull_number,o.channel,o.state,o.updated_at,o.project_id,
 o.reason IN ('capture_invalid','coverage_incomplete','execution_interrupted') AND EXISTS(SELECT 1 FROM review_execution_evidence v WHERE v.attempt_id=o.attempt_id),
 coalesce((SELECT r.execution_ended_at FROM review_execution_reservations r WHERE r.attempt_id=o.attempt_id AND r.action_class='cli'),'')`+stuckOperationFrom+`
 WHERE o.state IN ('preparing','posting','active','uncertain') AND o.updated_at<? AND NOT (`+importBlocked+`)
 AND o.updated_at<(`+laneCutoff+`)
 AND NOT EXISTS(SELECT 1 FROM review_execution_transitions t WHERE t.attempt_id=o.attempt_id AND t.created_at>=(`+laneCutoff+`))
 AND NOT EXISTS(SELECT 1 FROM review_hosted_reply_waits w WHERE w.operation_id=o.id AND w.state='waiting' AND w.deadline_at>?)
 AND NOT (o.channel='hosted' AND EXISTS(
   SELECT 1 FROM review_activity_evidence e
   JOIN review_execution_attempts a ON a.id=e.attempt_id AND a.operation_id=o.id
   WHERE e.attempt_id=o.attempt_id AND e.project_id=o.project_id
   AND json_extract(e.body_json,'$.attempt_id')=o.attempt_id AND json_extract(e.body_json,'$.head_sha')=o.head_sha
   AND json_extract(e.body_json,'$.trigger_id')=a.external_id
   AND json_extract(e.body_json,'$.check_run_id')>0 AND json_extract(e.body_json,'$.check_finished_at') IS NULL
   AND CASE WHEN json_extract(e.body_json,'$.check_started_at') IS NULL THEN o.updated_at>=?
            ELSE julianday(json_extract(e.body_json,'$.check_started_at'))>julianday(?) END))
 ORDER BY o.state,o.created_at,o.id`, candidates, stamp(cutoff), hosted, general, hosted, general, stamp(now), general, hosted)
	if err != nil {
		return f, err
	}
	defer rows.Close()
	for rows.Next() {
		var id, project, channel, state, updated, projectID, ended string
		var pull int64
		var settleable bool
		if err = rows.Scan(&id, &project, &pull, &channel, &state, &updated, &projectID, &settleable, &ended); err != nil {
			return f, err
		}
		age := duration(now.Sub(parse(updated)))
		if channel == "hosted" && (state == "active" || state == "uncertain") {
			f.problems = append(f.problems, observation{kind: "stuck_review_operation", subject: id, severity: "warning",
				coordinatorOf: projectID, coordinatorSteps: hostedWaitSteps,
				detail: fmt.Sprintf("%s PR #%d: the Hosted review has been %s for %s without a verified result.", project, pull, state, age)})
			continue
		}
		if channel == "cli" && state == "uncertain" && settleable {
			f.problems = append(f.problems, observation{kind: "stuck_review_operation", subject: id, severity: "warning", coordinatorOf: projectID, coordinatorSteps: cliEndSteps(id, ended != ""), detail: fmt.Sprintf("%s PR #%d: a CLI review stopped %s ago with an incomplete result. %s Only this PR's CLI reviews wait.", project, pull, age, cliEnded(now, ended))})
			continue
		}
		f.problems = append(f.problems, observation{kind: "stuck_review_operation", subject: id, severity: "warning", detail: fmt.Sprintf("%s PR #%d: the %s review has been %s with no change for %s and no live observer activity.", project, pull, channelName(channel), state, age)})
	}
	if err = rows.Err(); err != nil {
		return f, err
	}
	rows.Close()
	unread, err := tx.QueryContext(ctx, stuckOperationSource+`o.id,o.project_id,o.attempt_id,o.state,p.name,o.pull_number,o.updated_at`+stuckOperationFrom+`
 WHERE o.state='failed' AND o.updated_at<? AND `+reviewexec.HostedUnreadUndecidedSQL("o")+` AND NOT `+reviewexec.HostedPullClosedSQL("o")+`
 OR o.updated_at<? AND `+importBlocked+`
 ORDER BY o.created_at,o.id`, candidates, stamp(now.Add(-unreadAfter)), stamp(now.Add(-importBlockedAfter)))
	if err != nil {
		return f, err
	}
	defer unread.Close()
	for unread.Next() {
		var id, projectID, attempt, state, project, updated string
		var pull int64
		if err = unread.Scan(&id, &projectID, &attempt, &state, &project, &pull, &updated); err != nil {
			return f, err
		}
		// A review still being reread by its observer cannot be settled yet.
		coordinatorOf := ""
		if state == "failed" {
			coordinatorOf = projectID
		}
		f.problems = append(f.problems, observation{kind: "stuck_review_operation", subject: id, severity: "warning", escalate: unreadEscalate, coordinatorOf: coordinatorOf, coordinatorSteps: unreadSteps(attempt), detail: fmt.Sprintf("%s PR #%d: a Hosted review that finished %s could not be read. This is a FireController import fault: fix the decoder, then recover the capture (review_hosted_recover if the request has ended; otherwise the running observer reads it again by itself). The Hosted lane waits until then.", project, pull, ago(now, updated))})
	}
	if err = unread.Err(); err != nil {
		return f, err
	}
	unread.Close()
	recent, err := json.Marshal(partly)
	if err != nil {
		return f, err
	}
	missing, err := tx.QueryContext(ctx, stuckOperationSource+`o.id,o.project_id,o.attempt_id,p.name,o.pull_number,o.updated_at`+stuckOperationFrom+`
 WHERE `+reviewexec.HostedPartlyReadSQL+` AND NOT `+reviewexec.HostedPullClosedSQL("o")+`
 ORDER BY o.created_at,o.id`, string(recent))
	if err != nil {
		return f, err
	}
	defer missing.Close()
	for missing.Next() {
		var id, projectID, attempt, project, updated string
		var pull int64
		if err = missing.Scan(&id, &projectID, &attempt, &project, &pull, &updated); err != nil {
			return f, err
		}
		f.problems = append(f.problems, observation{kind: "stuck_review_operation", subject: id, severity: "warning", escalate: unreadEscalate, coordinatorOf: projectID, coordinatorSteps: unreadSteps(attempt), detail: fmt.Sprintf("%s PR #%d: a Hosted review that finished %s was imported, but some of its findings could not be read. This is a FireController import fault: fix the decoder. The PR's merge is held until someone records them by hand and releases it (review_hosted_unread_read, review_hosted_release).", project, pull, ago(now, updated))})
	}
	if err = missing.Err(); err != nil {
		return f, err
	}
	missing.Close()
	faultCutoff := stamp(now.Add(-faultStopAfter))
	faults, err := tx.QueryContext(ctx, stuckOperationSource+`o.id,o.project_id,p.name,o.pull_number,o.channel,o.state,o.reason,o.updated_at,
 `+reviewexec.PreparationRetryOverdueSQL("o")+` AS missed_retry`+stuckOperationFrom+`
 WHERE (missed_retry OR `+reviewexec.FaultStopSQL("o")+` OR `+reviewexec.FaultRetryOverdueSQL("o")+`) AND o.updated_at<? AND o.updated_at>=? AND NOT `+reviewexec.HostedPullClosedSQL("o")+` AND NOT (o.state='failed' AND `+reviewexec.HostedUnreadUndecidedSQL("o")+`)
 AND NOT EXISTS(SELECT 1 FROM review_operations n WHERE n.project_id=o.project_id AND n.pull_number=o.pull_number AND n.channel=o.channel AND n.id<>o.id AND (n.created_at>o.created_at OR n.created_at=o.created_at AND n.id>o.id))
 ORDER BY o.updated_at,o.id`, candidates, faultCutoff, faultCutoff, faultCutoff, stamp(now.Add(-faultStopMaxAge)))
	if err != nil {
		return f, err
	}
	defer faults.Close()
	type faultStop struct {
		missedRetry                                             bool
		id, projectID, project, channel, state, reason, updated string
		pull                                                    int64
	}
	var stops []faultStop
	for faults.Next() {
		var s faultStop
		if err = faults.Scan(&s.id, &s.projectID, &s.project, &s.pull, &s.channel, &s.state, &s.reason, &s.updated, &s.missedRetry); err != nil {
			return f, err
		}
		stops = append(stops, s)
	}
	if err = errors.Join(faults.Err(), faults.Close()); err != nil {
		return f, err
	}
	for _, s := range stops {
		detail := fmt.Sprintf("%s PR #%d: the %s review stopped %s (%s %s) and nothing newer has run. This is not a normal wait; check the operation, fix the cause and request the review again.", s.project, s.pull, channelName(s.channel), ago(now, s.updated), s.state, s.reason)
		if s.missedRetry {
			expected, err := reviewexec.PreparationRetryExpected(ctx, tx, s.projectID, s.channel, s.id, now, now.Add(-faultStopAfter))
			if err != nil {
				return f, err
			}
			if !expected {
				continue
			}
			f.problems = append(f.problems, observation{kind: "stuck_review_operation", subject: s.id, severity: "warning", coordinatorOf: s.projectID,
				detail: fmt.Sprintf("%s PR #%d: automatic %s preparation stopped %s (%s). Its retry is overdue. Check the queue before requesting another review.", s.project, s.pull, channelName(s.channel), ago(now, s.updated), s.reason)})
			continue
		}
		if s.reason == reviewexec.HostedRequestLostReason {
			detail = fmt.Sprintf("%s PR #%d: FireController keeps losing the connection while asking CodeRabbit for a Hosted review, last %s. Its request comment is not on the PR, so nothing was asked and no review was used. Only this PR waits. Check that GitHub accepts a comment on the PR, then request the review again (review_request).", s.project, s.pull, ago(now, s.updated))
		}
		f.problems = append(f.problems, observation{kind: "stuck_review_operation", subject: s.id, severity: "warning", detail: detail})
		// Automatic retries have run out (or never applied), so the PR's
		// owner hears too: operators alone left lanes on "Tried this commit"
		// unnoticed by the agents working the PR (21 Dec 2026, #225).
		owner, err := reviews.FollowerNoticeRecipient(ctx, tx, s.projectID, s.pull, false)
		if err != nil {
			return f, err
		}
		if owner != "" {
			f.problems = append(f.problems, observation{kind: "stuck_review_operation", subject: s.id + " owner", severity: "warning", detail: detail + " Automatic retries have stopped; request the review again once the cause is fixed.", project: s.projectID, recipient: owner})
		}
	}
	lanes, err := reviewexec.FailingLanes(ctx, tx)
	if err != nil {
		return f, err
	}
	for _, l := range lanes {
		f.problems = append(f.problems, observation{kind: "stuck_review_operation", subject: "queue " + l.ProjectID + " " + l.Channel, severity: "warning", detail: fmt.Sprintf("%s: checking the %s review queue has kept failing for %s (%s), so no automatic review starts there. Check the project's GitHub access, or the stored data the reason names. The last check was %s. FireController checks again by itself when it can, and this clears once a check works.", l.ProjectName, channelName(l.Channel), duration(now.Sub(l.Since)), l.Reason, ago(now, stamp(l.Last)))})
	}
	return f, nil
}

// blockedReviews turns review lanes held on an owner-fixed reason into owned
// conditions for the PR's review owner. The subject names the PR head, so a
// new push clears the old condition and starts afresh.
func blockedReviews(ctx context.Context, tx *sql.Tx, now time.Time) (finding, error) {
	f := finding{kind: "review_blocked", ok: true}
	pulls, err := reviewexec.BlockedPulls(ctx, tx, now.Add(-blockedLaneFresh))
	if err != nil {
		return f, err
	}
	for _, p := range pulls {
		owner := p.Recipient
		if owner == "" {
			if owner, err = reviews.FollowerNoticeRecipient(ctx, tx, p.ProjectID, p.PullNumber, false); err != nil {
				return f, err
			}
		}
		lanes := strings.Join(p.Lanes, " and ")
		detail := fmt.Sprintf("%s PR #%d at %s: the %s review lane is held (%s) and cannot review it.", p.ProjectName, p.PullNumber, p.Head[:12], lanes, p.Reason)
		if p.Reason == "parent_moved" {
			detail += " The PR head does not contain its parent PR's current head, or GitHub kept an old base commit the controller's same-base repair could not refresh. Restack this PR onto its parent's current head and push (pushes resolve this), or reapply the same base if the head already contains the parent."
		}
		if p.RestackConflict != "" {
			// Auto-restack hit a conflict: same condition, reworded in place.
			detail = fmt.Sprintf("%s PR #%d at %s: %s", p.ProjectName, p.PullNumber, p.Head[:12], p.RestackConflict)
		}
		if p.Reason == "target_changed" {
			detail = fmt.Sprintf("%s PR #%d: your %s review request was for head %s, but the PR moved to a new head before the review started, so it was not run. If you still want it, ask again for the current head; nothing else will.", p.ProjectName, p.PullNumber, lanes, p.Head[:12])
		}
		if p.Reason == reviewexec.HostedReplyWaitReason && p.HostedReplyOutcome == reviewexec.HostedReplySourceReadFailed {
			detail += " FireController could not verify the reply to its allowance query. Check the original query and any retry deadline. If a new request is still needed on this head, use abandon_reply_wait on the held operation first."
		} else if p.Reason == reviewexec.HostedReplyWaitReason && p.HostedReplyOutcome == reviewexec.HostedReplyCooldownElapsed {
			detail += " CodeRabbit replied with a cooldown that left no time for a follow-up before the deadline. No review started. Check CodeRabbit, then make one fresh Hosted review request."
		} else if p.Reason == reviewexec.HostedReplyWaitReason && p.HostedReplyOutcome == reviewexec.HostedReplyReplacementRequestCapacity {
			detail += " The Hosted wait expired, and FireController could not queue its replacement because review request capacity was full. If you still want the review, make one fresh Hosted review request after capacity frees up."
		} else if p.Reason == reviewexec.HostedReplyWaitReason {
			detail += " CodeRabbit did not answer FireController's rate-limit query through the reply wait and its one re-ask, or the retry chain reached its cap. Check CodeRabbit on the PR, then make one fresh Hosted review request; a newer request, a new push or closing the PR clears this."
		}
		if owner == "" {
			// Nobody to remind: recorded unowned, it goes straight to the
			// stuck work line, never to a notice, health issue or push.
			detail = "No review owner is assigned to this PR. " + detail
		}
		f.problems = append(f.problems, observation{kind: "review_blocked", subject: fmt.Sprintf("%s #%d %s %s", p.ProjectID, p.PullNumber, p.Head[:12], p.Reason), severity: "warning", detail: detail, project: p.ProjectID, recipient: owner})

		if p.Reason == "integration_blocked" && p.Recipient != "" {
			// The coordinator hears about it, and the PR's owner keeps pushing
			// to the branch, so it hears too (21 Dec 2026: #220's owner never
			// did and pushed four conflicting heads).
			prOwner, err := reviews.FollowerNoticeRecipient(ctx, tx, p.ProjectID, p.PullNumber, false)
			if err != nil {
				return f, err
			}
			if prOwner != "" && prOwner != owner {
				f.problems = append(f.problems, observation{kind: "review_blocked", subject: fmt.Sprintf("%s #%d %s %s owner", p.ProjectID, p.PullNumber, p.Head[:12], p.Reason), severity: "warning", detail: detail, project: p.ProjectID, recipient: prOwner})
			}
		}
	}
	return f, nil
}

// ErrBranchPushReceipt identifies an accepted branch push with no durable receipt.
var ErrBranchPushReceipt = errors.New("accepted branch health notification receipt could not be recorded")

const duePush = operatorIssue + ` AND (state='open' AND severity='critical' AND (last_push_at='' OR last_push_at<=?)
 OR state='resolved' AND last_push_at<>'' AND clear_pushed_at='' AND resolved_at>=?)`

// push sends due critical pushes and clear notices, reserving a bounded slot
// for one previously delivered branch issue's clearance before openings.
func (m *Monitor) push(ctx context.Context, now time.Time) error {
	if m.config.Pusher == nil {
		return nil
	}
	const pageLimit = 20
	const clearWindow = 7 * 24 * time.Hour
	repeatCutoff := stamp(now.Add(-pushRepeatAfter))
	var pending []Issue
	var reserved Issue
	m.mu.Lock()
	after := m.branchClearanceAfter
	normalAfter := m.normalPushAfter
	m.mu.Unlock()
	err := m.store.BackgroundRead(ctx, func(ctx context.Context, tx *sql.Tx) error {
		clearCutoff := stamp(m.config.Now().Add(-clearWindow))
		const clearance = `SELECT ` + issueColumns + ` FROM instance_health_issues WHERE ` + operatorIssue + `
 AND kind='branch_ci_failed' AND state='resolved' AND last_push_at<>'' AND clear_pushed_at='' AND resolved_at>=?
 ORDER BY (resolved_at,id)<=(?,?),resolved_at,id LIMIT 1`
		var err error
		reserved, err = scanIssue(tx.QueryRowContext(ctx, clearance, clearCutoff, after.at, after.id))
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if reserved.ID != "" {
			pending = append(pending, reserved)
		}
		rows, err := tx.QueryContext(ctx, `SELECT `+issueColumns+` FROM instance_health_issues WHERE `+duePush+
			` AND id<>? AND id>? ORDER BY id LIMIT ?`, repeatCutoff, clearCutoff, reserved.ID, normalAfter, pageLimit-len(pending))
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			i, err := scanIssue(rows)
			if err != nil {
				return err
			}
			pending = append(pending, i)
		}
		return errors.Join(rows.Err(), rows.Close())
	})
	if err != nil {
		return err
	}
	// Advance only after we've considered this normal candidate. Starting from
	// the ordinary lowest ID is unchanged until an opening is held or a send fails. An active
	// cursor continues across bounded pages and wraps at a short/empty page.
	advance := func(next string) {
		m.mu.Lock()
		defer m.mu.Unlock()
		if m.normalPushAfter == normalAfter {
			m.normalPushAfter = next
		}
		normalAfter = next
	}
	consider := func(queued Issue, held bool) {
		if queued.ID != reserved.ID && (held || normalAfter != "") {
			advance(queued.ID)
		}
	}
	var failed error
	for _, queued := range pending {
		var issue Issue
		var unreadableWatch bool
		err := m.store.BackgroundRead(ctx, func(ctx context.Context, tx *sql.Tx) error {
			var err error
			issue, err = scanIssue(tx.QueryRowContext(ctx, `SELECT `+issueColumns+` FROM instance_health_issues WHERE id=? AND state=? AND `+duePush,
				queued.ID, queued.State, repeatCutoff, stamp(m.config.Now().Add(-clearWindow))))
			if errors.Is(err, sql.ErrNoRows) {
				return nil
			}
			if err != nil || issue.Kind != branchCIKind || issue.State != "open" {
				return err
			}
			project, _, exact := strings.Cut(issue.Subject, " ")
			if !exact || project == "" {
				issue = Issue{}
				return nil
			}
			var active bool
			err = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM projects p WHERE p.id=?
 AND NOT EXISTS(SELECT 1 FROM project_archives a WHERE a.project_id=p.id))`, project).Scan(&active)
			if err != nil {
				return err
			}
			if !active {
				issue = Issue{}
				return nil
			}
			watch, err := core.ReadWatchedBranches(ctx, tx, project)
			if err != nil {
				unreadableWatch = true
				return err
			}
			matches := 0
			for _, branch := range watch.Branches {
				if short(branchSubject(project, branch), 160) == issue.Subject {
					matches++
				}
			}
			if matches != 1 {
				issue = Issue{}
			}
			return nil
		})
		if err != nil {
			failed = errors.Join(failed, err)
			if unreadableWatch && ctx.Err() == nil {
				consider(queued, true)
				continue
			}
			return failed
		}
		consider(queued, issue.ID == "" && queued.Kind == branchCIKind && queued.State == "open")
		if issue.ID == "" {
			continue
		}
		title, priority, body := phoneTitle(issue), "urgent", issue.Detail+" Issue "+issue.ID+" opened "+issue.FirstSeenAt+". Kind "+issue.Name()+"."
		column := "last_push_at"
		if issue.State == "resolved" {
			priority, body, column = "default", "Resolved "+issue.ResolvedAt+". Issue "+issue.ID+". Kind "+issue.Name()+".", "clear_pushed_at"
		}
		if err := ctx.Err(); err != nil {
			return errors.Join(failed, err)
		}
		if issue.ID == reserved.ID {
			m.mu.Lock()
			m.branchClearanceAfter.at, m.branchClearanceAfter.id = issue.ResolvedAt, issue.ID
			m.mu.Unlock()
		}
		if err := m.config.Pusher.Send(ctx, title, priority, body); err != nil {
			failed = errors.Join(failed, err)
			// Keep the success receipt empty, but let the next page get a turn.
			consider(queued, true)
			continue
		}
		// Finish the receipt for a known accepted notification even if the
		// detector tick ends. Do not suppress failed storage or commit errors.
		finalize, cancel := context.WithTimeout(context.WithoutCancel(ctx), pushTimeout)
		at := stamp(m.config.Now())
		var receiptConstraint bool
		err = m.store.BackgroundWrite(finalize, func(ctx context.Context, tx *sql.Tx) error {
			_, err := tx.ExecContext(ctx, `UPDATE instance_health_issues SET `+column+`=? WHERE id=?`, at, issue.ID)
			if err == nil {
				err = recordPhoneAlert(ctx, tx, m.config.Now().UTC(), PhoneAlert{Title: title, Priority: priority, Body: body, IssueID: issue.ID})
			}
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
			// No retry inside this pass: a later pass may redeliver if the
			// accepted transport could not be recorded.
			if receiptConstraint && finalizeErr == nil && ctx.Err() == nil {
				continue
			}
			return failed
		}
	}
	if len(pending) < pageLimit && normalAfter != "" {
		advance("")
	}
	return failed
}

// TestPush sends one test notice, at most once a minute.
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
	alert := PhoneAlert{Title: "FireController test alert", Priority: "default", Body: "Test push from FireController instance health. No action needed."}
	if err := m.config.Pusher.Send(ctx, alert.Title, alert.Priority, alert.Body); err != nil {
		return core.Fail("health_push_failed", "The test push could not be delivered.", 502)
	}
	// The alert is already on the phone, so failing to list it is not a failed push.
	if err := m.store.BackgroundWrite(context.WithoutCancel(ctx), func(ctx context.Context, tx *sql.Tx) error {
		return recordPhoneAlert(ctx, tx, m.config.Now().UTC(), alert)
	}); err != nil {
		m.config.Report(err)
	}
	return nil
}

// thresholds are the operator's health settings for one check.
type thresholds struct {
	diskWarn, diskCritical, memoryWarn int
	stuck, hostedStuck                 time.Duration
	restoreProofMaxAge                 time.Duration
}

func defaultThresholds() thresholds {
	return thresholds{diskWarnPercent, diskCriticalPercent, memoryWarnPercent, stuckAfter, hostedActiveStuckAfter, restoreProofMaxAge}
}

// readThresholds reads the instance health settings once per check. An
// unreadable value keeps its built-in default.
func readThresholds(ctx context.Context, store *core.Store) thresholds {
	t := defaultThresholds()
	if store == nil {
		return t
	}
	_ = store.BackgroundRead(ctx, func(ctx context.Context, tx *sql.Tx) error {
		read := func(key string, fallback int) int {
			value, err := opvars.IntSetting(ctx, tx, "", key)
			if err != nil {
				return fallback
			}
			return value
		}
		t.diskWarn = read(settingsmodel.DiskWarnPercent, t.diskWarn)
		t.diskCritical = read(settingsmodel.DiskCritPercent, t.diskCritical)
		t.memoryWarn = read(settingsmodel.MemoryPercent, t.memoryWarn)
		t.stuck = time.Duration(read(settingsmodel.StuckSeconds, int(t.stuck/time.Second))) * time.Second
		t.hostedStuck = time.Duration(read(settingsmodel.HostedStuck, int(t.hostedStuck/time.Second))) * time.Second
		t.restoreProofMaxAge = time.Duration(read(settingsmodel.RestoreProofDays, int(t.restoreProofMaxAge/(24*time.Hour)))) * 24 * time.Hour
		return nil
	})
	return t
}
