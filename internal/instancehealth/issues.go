package instancehealth

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/FireController-FireDevOps/FireController/internal/core"
	"github.com/FireController-FireDevOps/FireController/internal/inbox"
)

const (
	// Steady repeats only rewrite last_seen_at this often.
	seenWriteInterval = time.Hour
	reminderInterval  = 24 * time.Hour
	maxReminders      = 3
	// Resolved issues are kept this long, then pruned in small batches.
	resolvedRetention = 90 * 24 * time.Hour
	servicePrincipal  = "service-instance-health"
)

// Issue is one stored row. It never holds secrets or private paths.
type Issue struct {
	ID             string `json:"id"`
	Kind           string `json:"kind"`
	Subject        string `json:"subject,omitempty"`
	Severity       string `json:"severity"`
	State          string `json:"state"`
	FirstSeenAt    string `json:"first_seen_at"`
	LastSeenAt     string `json:"last_seen_at"`
	Occurrences    int64  `json:"occurrences"`
	Detail         string `json:"detail"`
	ResolvedAt     string `json:"resolved_at,omitempty"`
	ResolutionNote string `json:"resolution_note,omitempty"`
	NotifiedAt     string `json:"notified_at,omitempty"`
	Reminders      int    `json:"reminders"`
	LastReminderAt string `json:"last_reminder_at,omitempty"`
	LastPushAt     string `json:"last_push_at,omitempty"`
	// Triage is a controller_fault's evidence bundle, built on read; see triage.go.
	Triage *Triage `json:"triage,omitempty"`
	// An owned condition is an agent work wait: it notifies only Recipient in
	// ProjectID and is never an operator issue. EscalatedAt is a retired
	// column (the 24-hour escalation was removed 11 Dec 2026) that the
	// migration in reconcile clears. Kept off the wire for strict clients.
	ProjectID      string `json:"-"`
	Recipient      string `json:"-"`
	EscalatedAt    string `json:"-"`
	excludedWorker string
}

const issueColumns = `id,kind,subject,severity,state,first_seen_at,last_seen_at,occurrences,detail,resolved_at,resolution_note,notified_at,reminders,last_reminder_at,last_push_at,project_id,recipient,escalated_at,excluded_worker`

func scanIssue(row interface{ Scan(...any) error }) (Issue, error) {
	var i Issue
	err := row.Scan(&i.ID, &i.Kind, &i.Subject, &i.Severity, &i.State, &i.FirstSeenAt, &i.LastSeenAt, &i.Occurrences, &i.Detail, &i.ResolvedAt, &i.ResolutionNote, &i.NotifiedAt, &i.Reminders, &i.LastReminderAt, &i.LastPushAt, &i.ProjectID, &i.Recipient, &i.EscalatedAt, &i.excludedWorker)
	return i, err
}

// observation is one detector's finding that a problem is present now.
type observation struct {
	kind, subject, severity, detail string
	// escalate makes a warning critical once the issue has been open this long.
	escalate time.Duration
	// repeat counts a new discrete occurrence (an unclean start) immediately.
	repeat bool
	// renotify tells the operators again about an open issue whose cause
	// changed (a red branch failing on a different set of checks).
	renotify bool
	// An explicit report commits before its best-effort opening delivery.
	deferOpeningNotice bool
	// project and recipient make this an owned condition: only the
	// recipient worker is told, and it never reaches the operators.
	project, recipient, excludedWorker string
	// coordinatorOf and coordinatorSteps also tell that project's coordinator
	// what to do, once, about an operator issue it can clear.
	coordinatorOf, coordinatorSteps string
	// toldWorker of the same project hears once that its coordinator was asked.
	toldWorker, toldBody string
	// coordinatorRepositories is coordinatorOf for an issue that hits several
	// projects, by repository name.
	coordinatorRepositories []string
}

// finding is one detector's complete result for a kind. Open issues of an
// evaluated kind that are neither present nor kept are resolved.
type finding struct {
	kind     string
	ok       bool
	problems []observation
	keep     map[string]bool
	branches *branchFindings
	// A partial inventory can only resolve the subjects it actually read.
	// Nil preserves the normal complete-inventory behavior.
	resolveOnly map[string]bool
	// resolveAfter resolves an open issue once it has not been seen this long,
	// for kinds whose detector reports discrete events rather than a state.
	resolveAfter time.Duration
}

func stamp(t time.Time) string { return core.ReceiptTimestamp(t) }

func parse(value string) time.Time {
	t, err := time.Parse(time.RFC3339Nano, value)
	if err != nil {
		return time.Time{}
	}
	return t
}

func newIssueID() (string, error) {
	raw := make([]byte, 16)
	if _, err := rand.Read(raw); err != nil {
		return "", core.Fail("internal_error", "Secure randomness is unavailable.", 500)
	}
	return "health_issue_" + hex.EncodeToString(raw), nil
}

// short keeps a stored or sent text compact and printable.
func short(value string, limit int) string {
	value = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, strings.TrimSpace(value))
	if len(value) <= limit {
		return value
	}
	for limit > 0 && !utf8.RuneStart(value[limit]) {
		limit--
	}
	return value[:limit]
}

// Name is the display identity, kind plus subject.
func (i Issue) Name() string {
	if i.Subject == "" {
		return i.Kind
	}
	return i.Kind + ":" + i.Subject
}

type operators struct {
	home    string
	workers []string
}

func readOperators(ctx context.Context, tx *sql.Tx) (operators, error) {
	var o operators
	err := tx.QueryRowContext(ctx, `SELECT operations_home_project_id FROM instance_health_settings WHERE id=1`).Scan(&o.home)
	if errors.Is(err, sql.ErrNoRows) {
		return o, nil
	}
	if err != nil {
		return o, err
	}
	rows, err := tx.QueryContext(ctx, `SELECT worker_id FROM instance_operators WHERE project_id=? ORDER BY worker_id LIMIT 16`, o.home)
	if err != nil {
		return o, err
	}
	defer rows.Close()
	for rows.Next() {
		var worker string
		if err = rows.Scan(&worker); err != nil {
			return o, err
		}
		o.workers = append(o.workers, worker)
	}
	return o, rows.Err()
}

// notify sends one Controller notice per operator and reports whether any
// operator received it. A pending notice supersedes older ones for the issue.
func notify(ctx context.Context, tx *sql.Tx, ops operators, issue Issue, key, body string) (bool, error) {
	sent := false
	for _, worker := range ops.workers {
		id, err := inbox.PublishHealthNotice(ctx, tx, core.Scope{ProjectID: ops.home, PrincipalID: servicePrincipal}, "health:"+issue.ID+":"+key, worker, body, issue.ID, true)
		if err != nil {
			return sent, err
		}
		sent = sent || id != ""
	}
	return sent, nil
}

func noticeBody(issue Issue, lead string) string {
	return short(fmt.Sprintf("FireController health %s: [%s] %s. %s First seen %s. Read it with health_issue_read %s (CLI: fc health read %s); close a kind that does not clear itself with health_issue_resolve.", lead, issue.Severity, issue.Name(), issue.Detail, issue.FirstSeenAt, issue.ID, issue.ID), 2000)
}

// reconcile applies detector findings in one transaction: opens, bumps,
// escalates, reminds and resolves issues, and sends operator notices.
func reconcile(ctx context.Context, tx *sql.Tx, now time.Time, findings []finding) error {
	return newIssueScan(nil).reconcile(ctx, tx, now, findings)
}

func (scan issueScan) reconcile(ctx context.Context, tx *sql.Tx, now time.Time, findings []finding) error {
	ops, err := readOperators(ctx, tx)
	if err != nil {
		return err
	}
	at := stamp(now)
	if err = retireOwnedEscalations(ctx, tx, ops, at); err != nil {
		return err
	}
	var verifiedReviews []string
	var verifiedJobAttention []string
	for _, f := range findings {
		if !f.ok {
			continue
		}
		var held map[string]bool
		if f.branches != nil {
			watches, unreadable, err := core.WatchedBranchRoster(ctx, tx)
			if err != nil {
				return err
			}
			var current map[string]bool
			current, held = branchWriteFence(f.branches.watches, watches, f.branches.unreadable, unreadable)
			if err := reconcileBranchStates(ctx, tx, ops, f.branches, current, held, now); err != nil {
				return err
			}
		}
		present := map[string]bool{}
		for _, o := range f.problems {
			if f.branches != nil {
				if heldBranchSubject(o.subject, held) {
					continue
				}
				present[short(o.subject, 160)] = true
			} else {
				present[o.subject] = true
			}
			if o.kind == reviewIdleKind {
				verifiedReviews = append(verifiedReviews, o.subject)
			}
			if o.kind == jobQuietKind || o.kind == workerStartupKind {
				verifiedJobAttention = append(verifiedJobAttention, o.subject)
			}
			if err = observe(ctx, tx, ops, now, o); err != nil {
				return err
			}
		}
		if f.branches != nil {
			keep := map[string]bool{}
			for subject := range f.keep {
				keep[short(subject, 160)] = true
			}
			f.keep = keep
		}
		open, err := scan.open(ctx, tx, f.kind)
		if err != nil {
			return err
		}
		for _, issue := range open {
			if present[issue.Subject] || heldBranchSubject(issue.Subject, held) || f.resolveOnly != nil && !f.resolveOnly[issue.Subject] {
				continue
			}
			if f.resolveAfter > 0 {
				if now.Sub(parse(issue.LastSeenAt)) < f.resolveAfter {
					continue
				}
			} else if f.keep[issue.Subject] {
				continue
			}
			if err = resolve(ctx, tx, ops, issue, at, "cleared"); err != nil {
				return err
			}
		}
	}
	return remind(ctx, tx, ops, now, verifiedReviews, verifiedJobAttention)
}

// issueScan belongs to one monitor pass. A detector and the writer
// must check the same episodes, even if reports arrived between reads.
type issueScan struct {
	after   map[string]string
	checked map[string][]string
}

func newIssueScan(after map[string]string) issueScan {
	scan := issueScan{after: map[string]string{}, checked: map[string][]string{}}
	maps.Copy(scan.after, after)
	return scan
}

func (scan issueScan) open(ctx context.Context, tx *sql.Tx, kind string) ([]Issue, error) {
	const query = `SELECT ` + issueColumns + ` FROM instance_health_issues WHERE state='open' AND kind=?`
	if ids, ok := scan.checked[kind]; ok {
		if len(ids) == 0 {
			return nil, nil
		}
		keys, err := json.Marshal(ids)
		if err != nil {
			return nil, err
		}
		// Start with the checked IDs so a long queue does not require a full scan.
		rows, err := tx.QueryContext(ctx, `SELECT `+issueColumns+` FROM
   (SELECT value AS checked_id FROM json_each(?)) CROSS JOIN instance_health_issues
   WHERE id=checked_id AND state='open' AND kind=? ORDER BY subject`, string(keys), kind)
		if err != nil {
			return nil, err
		}
		return scanIssues(rows)
	}
	limit := 200
	if kind == reviewIdleKind {
		limit = reviewIdleBatch
	}
	// Empty subjects are valid, so the first page includes them.
	op, after := ">=", scan.after[kind]
	if after != "" {
		op = ">"
	}
	rows, err := tx.QueryContext(ctx, query+" AND subject"+op+"? ORDER BY subject LIMIT ?", kind, after, limit+1)
	if err != nil {
		return nil, err
	}
	issues, err := scanIssues(rows)
	if err != nil {
		return nil, err
	}
	delete(scan.after, kind)
	if len(issues) > limit {
		issues = issues[:limit]
		scan.after[kind] = issues[limit-1].Subject
	}
	ids := make([]string, len(issues))
	for i, issue := range issues {
		ids[i] = issue.ID
	}
	scan.checked[kind] = ids
	return issues, nil
}

func readOpenIssue(ctx context.Context, tx *sql.Tx, kind, subject string) (Issue, error) {
	return scanIssue(tx.QueryRowContext(ctx, `SELECT `+issueColumns+` FROM instance_health_issues WHERE kind=? AND subject=? AND state='open'`, kind, subject))
}

func observe(ctx context.Context, tx *sql.Tx, ops operators, now time.Time, o observation) error {
	if err := recordObservation(ctx, tx, ops, now, o); err != nil || o.coordinatorOf == "" && len(o.coordinatorRepositories) == 0 {
		return err
	}
	issue, err := readOpenIssue(ctx, tx, o.kind, short(o.subject, 160))
	if err != nil {
		return err
	}
	if o.coordinatorOf != "" {
		if err := tellCoordinator(ctx, tx, ops, issue, o.coordinatorOf, "", o.coordinatorSteps); err != nil {
			return err
		}
		return tellWorker(ctx, tx, issue, o.coordinatorOf, o.toldWorker, o.toldBody)
	}
	for _, repository := range o.coordinatorRepositories {
		var project string
		err := tx.QueryRowContext(ctx, `SELECT id FROM projects WHERE lower(repository)=lower(?) AND NOT EXISTS(SELECT 1 FROM project_archives a WHERE a.project_id=projects.id)`, repository).Scan(&project)
		if errors.Is(err, sql.ErrNoRows) {
			continue
		}
		if err == nil {
			err = tellCoordinator(ctx, tx, ops, issue, project, "", o.coordinatorSteps)
		}
		if err != nil {
			return err
		}
	}
	return nil
}

func recordObservation(ctx context.Context, tx *sql.Tx, ops operators, now time.Time, o observation) error {
	at := stamp(now)
	o.subject, o.detail = short(o.subject, 160), short(o.detail, 400)
	if o.project == "" || o.recipient == "" {
		o.project, o.recipient = "", ""
	}
	issue, err := readOpenIssue(ctx, tx, o.kind, o.subject)
	if errors.Is(err, sql.ErrNoRows) {
		id, err := newIssueID()
		if err != nil {
			return err
		}
		issue = Issue{ID: id, Kind: o.kind, Subject: o.subject, Severity: o.severity, State: "open", FirstSeenAt: at, LastSeenAt: at, Occurrences: 1, Detail: o.detail, ProjectID: o.project, Recipient: o.recipient}
		if !o.deferOpeningNotice {
			if sent, err := notifyIssue(ctx, tx, ops, issue, "open", now); err != nil {
				return err
			} else if sent {
				issue.NotifiedAt = at
			}
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO instance_health_issues(`+issueColumns+`,clear_pushed_at) VALUES(?,?,?,?,?,?,?,?,?,'','',?,0,'','',?,?,'',?,'')`, issue.ID, issue.Kind, issue.Subject, issue.Severity, issue.State, issue.FirstSeenAt, issue.LastSeenAt, issue.Occurrences, issue.Detail, issue.NotifiedAt, issue.ProjectID, issue.Recipient, o.excludedWorker)
		return err
	}
	if err != nil {
		return err
	}
	severity := o.severity
	if severity == "warning" && o.escalate > 0 && now.Sub(parse(issue.FirstSeenAt)) > o.escalate {
		severity = "critical"
	}
	// A changed owner takes over from the next reminder; no extra notice.
	changed := severity != issue.Severity || o.detail != issue.Detail || o.project != issue.ProjectID || o.recipient != issue.Recipient
	if !o.repeat && !changed && now.Sub(parse(issue.LastSeenAt)) < seenWriteInterval {
		return nil
	}
	_, err = tx.ExecContext(ctx, `UPDATE instance_health_issues SET severity=?,detail=?,last_seen_at=?,occurrences=occurrences+1,project_id=?,recipient=? WHERE id=? AND state='open'`, severity, o.detail, at, o.project, o.recipient, issue.ID)
	if err != nil || !o.renotify || o.recipient != "" {
		return err
	}
	issue.Severity, issue.Detail = severity, o.detail
	_, err = notify(ctx, tx, ops, issue, "changed:"+at, noticeBody(issue, "issue changed"))
	return err
}

// deliverReportedOpening runs after the authorized report has committed. It
// may race the monitor or a resolution; only an open, pending report can send.
func deliverReportedOpening(ctx context.Context, store *core.Store, id string) error {
	return store.BackgroundWrite(ctx, func(ctx context.Context, tx *sql.Tx) error {
		issue, err := scanIssue(tx.QueryRowContext(ctx, `SELECT `+issueColumns+` FROM instance_health_issues
 WHERE id=? AND state='open' AND notified_at='' AND recipient='' AND kind IN ('wake_failed','wake_stuck','controller_fault')`, id))
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		ops, err := readOperators(ctx, tx)
		if err != nil {
			return err
		}
		now := time.Now().UTC()
		sent, err := notifyIssue(ctx, tx, ops, issue, "open", now)
		if err != nil || !sent {
			return err
		}
		_, err = tx.ExecContext(ctx, `UPDATE instance_health_issues SET notified_at=? WHERE id=?`, stamp(now), issue.ID)
		return err
	})
}

func resolve(ctx context.Context, tx *sql.Tx, ops operators, issue Issue, at, note string) error {
	for _, project := range []string{ops.home, issue.ProjectID} {
		if project == "" {
			continue
		}
		if err := inbox.SupersedeHealthAttention(ctx, tx, project, issue.ID); err != nil {
			return err
		}
	}
	if err := withdrawCoordinatorCopies(ctx, tx, issue.ID); err != nil {
		return err
	}
	// No resolved notice: it needs no action, and every inbox message wakes
	// its recipient. Superseding the open notices is the whole signal.
	_, err := tx.ExecContext(ctx, `UPDATE instance_health_issues SET state='resolved',resolved_at=?,resolution_note=? WHERE id=? AND state='open'`, at, short(note, 400), issue.ID)
	return err
}

// Owned conditions follow one schedule: a notice to the owner when opened, a
// reminder an hour later, then one every four hours while the condition stays
// open. They are agent work waits, not faults, so they never escalate to the
// operators, the banner or the push topic; a front-of-queue wait whose owner
// ignored several reminders shows as stuck work instead (stuck_work.go).
// Operator issues keep the daily schedule of at most three reminders. See
// docs/instance-health.md#owned-conditions.
// The cadence comes from each project's reminder settings; the prefilter
// below uses the settings' lowest bound and the loop applies the exact value.
const ownerReminderFloor = 300 * time.Second

// operatorIssue excludes agent work waits from every operator surface: the
// issue list and banner, operator notices and pushes. review_blocked is the
// owned-condition kind; an owned row of any kind is excluded as well.
const operatorIssue = `kind NOT IN ('review_blocked','job_blocked','job_quiet','worker_startup_missing') AND recipient=''`

// retireOwnedEscalations migrates rows from the removed 24-hour escalation
// (9c903ab6): an escalated owned condition drops back to a warning and its
// operator notice is withdrawn. Owner reminders are untouched. Idempotent;
// after the first pass it matches nothing.
func retireOwnedEscalations(ctx context.Context, tx *sql.Tx, ops operators, at string) error {
	rows, err := tx.QueryContext(ctx, `SELECT `+issueColumns+` FROM instance_health_issues WHERE state='open' AND escalated_at<>'' LIMIT 200`)
	if err != nil {
		return err
	}
	stale, err := scanIssues(rows)
	if err != nil {
		return err
	}
	for _, issue := range stale {
		if ops.home != "" && ops.home != issue.ProjectID {
			if err = inbox.SupersedeHealthAttention(ctx, tx, ops.home, issue.ID); err != nil {
				return err
			}
		}
		if _, err = tx.ExecContext(ctx, `UPDATE instance_health_issues SET escalated_at='',severity='warning' WHERE id=?`, issue.ID); err != nil {
			return err
		}
	}
	return nil
}

// notifyIssue sends an issue's open or reminder notice to whoever it is
// currently for: its owner, or the operators.
func notifyIssue(ctx context.Context, tx *sql.Tx, ops operators, issue Issue, key string, now time.Time) (bool, error) {
	if issue.Recipient == "" && (issue.Kind == "review_blocked" || issue.Kind == jobQuietKind || issue.Kind == workerStartupKind) {
		return false, nil // An unowned work wait is shown as stuck work only.
	}
	if issue.Recipient == "" {
		lead := "issue opened"
		if key != "open" {
			lead = key
		}
		body := noticeBody(issue, lead)
		if key == "open" && issue.Kind == "controller_fault" {
			triage, err := buildTriage(ctx, tx, issue, now)
			if err != nil {
				return false, err
			}
			body = triageNoticeBody(body, triage)
		}
		if key == "open" {
			if err := tellWakeCoordinator(ctx, tx, ops, issue); err != nil {
				return false, err
			}
		}
		return notify(ctx, tx, ops, issue, key, body)
	}
	if issue.Kind == branchCIKind && key == "open" && !scheduledIssue(issue) {
		// With the coordinator feed on, its red-branch notice already told this
		// coordinator; the condition adds only the reminders.
		// The feed skips an operator of the operations home project.
		feed, _, err := inbox.CoordinatorFeedRecipient(ctx, tx, issue.ProjectID)
		if err != nil {
			return false, err
		}
		if feed == issue.Recipient && !(issue.ProjectID == ops.home && slices.Contains(ops.workers, feed)) {
			return true, nil
		}
	}
	id, err := inbox.PublishHealthNotice(ctx, tx, core.Scope{ProjectID: issue.ProjectID, PrincipalID: servicePrincipal}, "health:"+issue.ID+":"+key, issue.Recipient, ownerNoticeBody(issue, key, now), issue.ID, true)
	return id != "", err
}

func ownerNoticeBody(issue Issue, key string, now time.Time) string {
	lead := "FireController: blocked."
	if key != "open" {
		lead = fmt.Sprintf("FireController reminder: still blocked after %s.", duration(now.Sub(parse(issue.FirstSeenAt))))
	}
	if issue.Kind == jobQuietKind || issue.Kind == workerStartupKind {
		return fmt.Sprintf("FireController: %s This notice repeats after one hour, then every four hours until the condition clears.", issue.Detail)
	}
	if issue.Kind == jobBlockedKind {
		return fmt.Sprintf("%s %s FireController reminds you after one hour, then every four hours until the condition clears.", lead, issue.Detail)
	}
	if scheduledIssue(issue) {
		return short(fmt.Sprintf("FireController: %s You are this project's coordinator, so this is yours, not an operator alert. It repeats daily up to %d times, and clears itself once the workflow passes or is disabled. Condition %s.", issue.Detail, maxReminders, issue.ID), 2000)
	}
	if issue.Kind == branchCIKind {
		return short(fmt.Sprintf("FireController: %s You are this project's coordinator, so this is yours, not an operator alert. It repeats after one hour, then every four hours, and clears itself once the branch is green. Condition %s.", issue.Detail, issue.ID), 2000)
	}
	return short(fmt.Sprintf("%s %s This notice repeats an hour after it opens and then every four hours until the condition clears. It is your work, not an instance fault: it never goes to the operators' health alerts, but if it holds up the front of a queue for many hours the operators see it as stuck work. Condition %s.", lead, issue.Detail, issue.ID), 2000)
}

// remind sends due first notices, reminders and escalations.
func remind(ctx context.Context, tx *sql.Tx, ops operators, now time.Time, verifiedReviews []string, verifiedJobAttention ...[]string) error {
	if err := remindOwners(ctx, tx, ops, now, verifiedReviews, verifiedJobAttention...); err != nil {
		return err
	}
	if len(ops.workers) == 0 {
		return nil
	}
	cutoff := stamp(now.Add(-reminderInterval))
	rows, err := tx.QueryContext(ctx, `SELECT `+issueColumns+` FROM instance_health_issues WHERE state='open' AND `+operatorIssue+` AND (notified_at='' OR reminders<? AND max(notified_at,last_reminder_at)<=?) LIMIT 50`, maxReminders, cutoff)
	if err != nil {
		return err
	}
	due, err := scanIssues(rows)
	if err != nil {
		return err
	}
	at := stamp(now)
	for _, issue := range due {
		if issue.NotifiedAt == "" {
			sent, err := notifyIssue(ctx, tx, ops, issue, "open", now)
			if err != nil {
				return err
			}
			if sent {
				if _, err = tx.ExecContext(ctx, `UPDATE instance_health_issues SET notified_at=? WHERE id=?`, at, issue.ID); err != nil {
					return err
				}
			}
			continue
		}
		n := issue.Reminders + 1
		sent, err := notify(ctx, tx, ops, issue, fmt.Sprintf("reminder:%d", n), noticeBody(issue, fmt.Sprintf("reminder %d of %d, still open", n, maxReminders)))
		if err != nil {
			return err
		}
		if !sent {
			// Keep the original retry spacing and bounded queue progress,
			// but do not charge an attempt that delivered to nobody.
			n = issue.Reminders
		}
		if _, err = tx.ExecContext(ctx, `UPDATE instance_health_issues SET reminders=?,last_reminder_at=? WHERE id=?`, n, at, issue.ID); err != nil {
			return err
		}
	}
	return nil
}

// remindOwners runs the owned-condition schedule. A reminder counter only
// grows while its condition stays open, so each notice key is used once.
func remindOwners(ctx context.Context, tx *sql.Tx, ops operators, now time.Time, verifiedReviews []string, verifiedJobAttention ...[]string) error {
	// A bounded/uncertain monitor pass retains the row silently. Repeated
	// notices require affirmative debt and owner proof from this very
	// reconciliation, not merely an old open row.
	reviewKeys, err := json.Marshal(verifiedReviews)
	if err != nil {
		return err
	}
	var verified []string
	if len(verifiedJobAttention) > 0 {
		verified = verifiedJobAttention[0]
	}
	jobKeys, err := json.Marshal(verified)
	if err != nil {
		return err
	}
	rows, err := tx.QueryContext(ctx, `SELECT `+issueColumns+` FROM instance_health_issues WHERE state='open' AND recipient<>'' AND (notified_at=''
 OR reminders=0 AND max(notified_at,last_reminder_at)<=? OR reminders>0 AND max(notified_at,last_reminder_at)<=?)
 AND (kind<>'job_blocked' OR NOT EXISTS(SELECT 1 FROM job_usage_holds h WHERE h.project_id=instance_health_issues.project_id
 AND h.job_id=substr(instance_health_issues.subject,length(instance_health_issues.project_id)+2) AND h.until_unix>?))
 AND (kind<>'job_blocked' OR NOT EXISTS(SELECT 1 FROM project_archives a WHERE a.project_id=instance_health_issues.project_id))
 AND (kind<>'review_blocked' OR subject IN (SELECT value FROM json_each(?)))
 AND (kind NOT IN ('job_quiet','worker_startup_missing') OR subject IN (SELECT value FROM json_each(?))) ORDER BY first_seen_at LIMIT 500`,
		stamp(now.Add(-ownerReminderFloor)), stamp(now.Add(-ownerReminderFloor)), now.Unix(), string(reviewKeys), string(jobKeys))
	if err != nil {
		return err
	}
	due, err := scanIssues(rows)
	if err != nil {
		return err
	}
	at := stamp(now)
	cadences := map[string][2]time.Duration{}
	for _, issue := range due {
		if issue.Kind == jobBlockedKind {
			if err = refreshJobBlockerOwner(ctx, tx, &issue, at); err != nil {
				return err
			}
			if issue.Recipient == "" {
				continue
			}
		}
		if issue.NotifiedAt == "" {
			if sent, err := notifyIssue(ctx, tx, ops, issue, "open", now); err != nil {
				return err
			} else if sent {
				if _, err = tx.ExecContext(ctx, `UPDATE instance_health_issues SET notified_at=? WHERE id=?`, at, issue.ID); err != nil {
					return err
				}
			}
			continue
		}
		cadence, known := cadences[issue.ProjectID]
		if !known {
			cadence[0], cadence[1] = inbox.ReminderCadence(ctx, tx, issue.ProjectID)
			cadences[issue.ProjectID] = cadence
		}
		every := cadence[1]
		if issue.Reminders == 0 {
			every = cadence[0]
		}
		if scheduledIssue(issue) {
			if issue.Reminders >= maxReminders {
				continue
			}
			every = scheduledReminder
		}
		last := issue.NotifiedAt
		if issue.LastReminderAt > last {
			last = issue.LastReminderAt
		}
		if issue.Kind == jobBlockedKind || issue.Kind == jobQuietKind {
			delay, err := jobUsageDelay(ctx, tx, issue.ProjectID, strings.TrimPrefix(issue.Subject, issue.ProjectID+"/"), parse(last).Unix())
			if err != nil {
				return err
			}
			every += delay
		}
		if now.Before(parse(last).Add(every)) {
			continue
		}
		// The physical counter is capped for the operator schedule. Owned
		// reminders continue every four hours; the last delivery timestamp
		// supplies the durable idempotency boundary after the cap.
		n := min(issue.Reminders+1, maxReminders)
		key := fmt.Sprintf("reminder:%d", n)
		if issue.Reminders == maxReminders {
			key = "reminder:after:" + last
		}
		if _, err := notifyIssue(ctx, tx, ops, issue, key, now); err != nil {
			return err
		}
		if issue.Reminders == 0 {
			if err = copyStuckReviewToCoordinator(ctx, tx, issue, now); err != nil {
				return err
			}
		}
		if _, err = tx.ExecContext(ctx, `UPDATE instance_health_issues SET reminders=?,last_reminder_at=? WHERE id=?`, n, at, issue.ID); err != nil {
			return err
		}
	}
	return nil
}

func scanIssues(rows *sql.Rows) ([]Issue, error) {
	defer rows.Close()
	var out []Issue
	for rows.Next() {
		issue, err := scanIssue(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, issue)
	}
	// A read that stopped early is an error, not a shorter list.
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return out, rows.Close()
}

// pruneResolved drops old resolved rows in one bounded batch. It keeps the
// reports of unreadable review records: backups pass over the records they name.
func pruneResolved(ctx context.Context, tx *sql.Tx, now time.Time) error {
	_, err := tx.ExecContext(ctx, `DELETE FROM instance_health_issues WHERE id IN (SELECT id FROM instance_health_issues WHERE state='resolved' AND last_seen_at<? AND subject NOT LIKE 'review\_record\_unreadable/%' ESCAPE '\' ORDER BY last_seen_at LIMIT 100)`, stamp(now.Add(-resolvedRetention)))
	return err
}

// ObserveControllerFault opens (or re-sees) a controller_fault the service
// itself detects, notifying the instance operators like a reported one.
func ObserveControllerFault(ctx context.Context, store *core.Store, subject, detail string) error {
	return store.BackgroundWrite(ctx, func(ctx context.Context, tx *sql.Tx) error {
		ops, err := readOperators(ctx, tx)
		if err != nil {
			return err
		}
		return observe(ctx, tx, ops, time.Now().UTC(), observation{kind: "controller_fault", subject: subject, severity: "warning", escalate: reportEscalate, detail: detail})
	})
}

// triageNoticeBody appends a fault's triage bundle to its alert, cut to fit
// one inbox message.
func triageNoticeBody(body string, triage *Triage) string {
	if triage == nil {
		return body
	}
	out := body + "\n\n" + triage.Text()
	for len(out) > 16000 {
		_, size := utf8.DecodeLastRuneInString(out)
		out = out[:len(out)-size]
	}
	return out
}
