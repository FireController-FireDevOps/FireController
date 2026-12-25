package instancehealth

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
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
}

const issueColumns = `id,kind,subject,severity,state,first_seen_at,last_seen_at,occurrences,detail,resolved_at,resolution_note,notified_at,reminders,last_reminder_at,last_push_at`

func scanIssue(row interface{ Scan(...any) error }) (Issue, error) {
	var i Issue
	err := row.Scan(&i.ID, &i.Kind, &i.Subject, &i.Severity, &i.State, &i.FirstSeenAt, &i.LastSeenAt, &i.Occurrences, &i.Detail, &i.ResolvedAt, &i.ResolutionNote, &i.NotifiedAt, &i.Reminders, &i.LastReminderAt, &i.LastPushAt)
	return i, err
}

// observation is one detector's finding that a problem is present now.
type observation struct {
	kind, subject, severity, detail string
	reportIdentity                  string
	// escalate makes a warning critical once the issue has been open this long.
	escalate time.Duration
	// repeat counts a new discrete occurrence (an unclean start) immediately.
	repeat bool
}

// finding is one detector's complete result for a kind. Open issues of an
// evaluated kind that are neither present nor kept are resolved.
type finding struct {
	branches *branchFindings
	kind     string
	ok       bool
	problems []observation
	keep     map[string]bool
	// Explicit recovery evidence, if non-nil, replaces the generic open-issue
	// selection. A detector may have authoritatively recovered none this tick.
	recovered []Issue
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
	subject := short(i.Subject, 160)
	if subject == "" {
		return i.Kind
	}
	return i.Kind + ":" + subject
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
	rows, err := tx.QueryContext(ctx, `SELECT o.worker_id FROM instance_operators o
 JOIN workers w ON w.project_id=o.project_id AND w.id=o.worker_id
 WHERE o.project_id=? AND NOT EXISTS (
  SELECT 1 FROM worker_retirements r WHERE r.project_id=w.project_id AND r.worker_id=w.id
 ) ORDER BY o.worker_id LIMIT ?`, o.home, maxOperators)
	if err != nil {
		return o, err
	}
	defer rows.Close()
	var undeliverable int
	for rows.Next() {
		var worker string
		if err = rows.Scan(&worker); err != nil {
			return o, err
		}
		// Legacy settings can retain an active worker whose ID is valid for
		// membership but not for the inbox. This is the only condition
		// skipped; valid-recipient delivery and storage errors still propagate.
		if !core.ValidMessageReplayID(worker) {
			undeliverable++
			continue
		}
		o.workers = append(o.workers, worker)
	}
	if err := rows.Err(); err != nil {
		return o, err
	}
	if undeliverable > 0 {
		slog.WarnContext(ctx, "Instance health skipped inbox-ineligible retained operators", "count", undeliverable)
	}
	return o, nil
}

// notify sends one Controller notice per operator and reports whether any
// operator received it.
func notify(ctx context.Context, tx *sql.Tx, ops operators, issue Issue, key, body string) (bool, error) {
	var covered []string
	if issue.Kind == branchCIKind && key == "open" && len(ops.workers) > 0 {
		origin, _, _ := strings.Cut(issue.Subject, " ")
		if origin == ops.home {
			opening, err := readBranchOperatorOpening(ctx, tx, issue.Subject)
			if err != nil {
				return false, err
			}
			if !canRetainBranchOperatorCoverage(opening, issue, ops.home) {
				return false, errBranchOpeningCoverage
			}
		}
		receipt, err := readBranchContactOpening(ctx, tx, issue.Subject)
		if err != nil {
			return false, err
		}
		if receipt.Issue == issue.ID && receipt.Project == ops.home {
			covered = receipt.Workers
		}
	}
	sent := false
	for _, worker := range ops.workers {
		if slices.Contains(covered, worker) {
			sent = true
			continue
		}
		id, err := inbox.PublishControllerMessage(ctx, tx, core.Scope{ProjectID: ops.home, PrincipalID: servicePrincipal}, "health:"+issue.ID+":"+key, worker, body)
		if err != nil {
			return sent, err
		}
		if id != "" && issue.Kind == branchCIKind && key == "open" {
			if err := recordBranchOperatorDelivery(ctx, tx, issue, ops.home, worker); err != nil {
				return sent, err
			}
		}
		sent = sent || id != ""
	}
	return sent, nil
}

func noticeBody(issue Issue, lead string) string {
	return short(fmt.Sprintf("FireController health %s: [%s] %s. %s First seen %s. Read it with health_issue_read %s (CLI: fc health read %s); close a kind that does not clear itself with health_issue_resolve.", lead, issue.Severity, issue.Name(), issue.Detail, issue.FirstSeenAt, issue.ID, issue.ID), 2000)
}

// New controller fault episodes can fan out to every instance operator.
// Keep each project's open and daily episodes bounded while letting it
// update or resolve anything it already reported.
func checkFaultReportBudget(ctx context.Context, tx *sql.Tx, partition, identity string, now time.Time) error {
	const maxFaultEpisodes = 20
	const projectRange = `kind='controller_fault' AND report_identity<>'' AND report_identity>=? AND report_identity<?`
	start, end := partition+":", partition+";" // ':' and ';' are consecutive in binary order.
	cutoff := stamp(now.Add(-24 * time.Hour))
	var blocked bool
	err := tx.QueryRowContext(ctx, `SELECT NOT EXISTS(
  SELECT 1 FROM instance_health_issues WHERE state='open' AND kind='controller_fault' AND report_identity=?
 ) AND (EXISTS(
  SELECT 1 FROM instance_health_issues WHERE state='open' AND `+projectRange+` LIMIT 1 OFFSET ?
 ) OR EXISTS(
  SELECT 1 FROM instance_health_issues WHERE state IN ('open','resolved') AND first_seen_at>=? AND `+projectRange+` LIMIT 1 OFFSET ?
 ))`, identity, start, end, maxFaultEpisodes-1, cutoff, start, end, maxFaultEpisodes-1).Scan(&blocked)
	if err != nil {
		return err
	}
	if blocked {
		return core.Fail("rate_limited", "This project has reached the open or 24-hour controller fault report limit. Existing reports can still be updated or resolved.", 429)
	}
	return nil
}

// Existing owned work stays outside operator health reads, reminders and pushes.
const operatorIssue = `kind NOT IN ('review_blocked','job_blocked') AND recipient=''`

// reconcileFindings persists detector state without consulting operators or
// publishing notices. The monitor delivers due notices after this commits.
func reconcileFindings(ctx context.Context, tx *sql.Tx, now time.Time, findings []finding) error {
	var err error
	at := stamp(now)
	for _, f := range findings {
		if !f.ok {
			continue
		}
		present := map[string]bool{}
		for _, o := range f.problems {
			o.subject = short(o.subject, 160)
			present[o.subject] = true
			if err = observe(ctx, tx, now, o, nil); err != nil {
				return err
			}
		}
		open := f.recovered
		if open == nil {
			open, err = openIssues(ctx, tx, f.kind)
			if err != nil {
				return err
			}
		}
		for _, issue := range open {
			if present[issue.Subject] {
				continue
			}
			if f.resolveAfter > 0 {
				if now.Sub(parse(issue.LastSeenAt)) < f.resolveAfter {
					continue
				}
			} else if f.keep[issue.Subject] {
				continue
			}
			if err = resolve(ctx, tx, issue, at, "cleared"); err != nil {
				return err
			}
		}
	}
	return nil
}

// Page in subject order so a persistent red prefix cannot starve recovery.
func recoverableBranchIssues(ctx context.Context, tx *sql.Tx, after string) ([]Issue, string, error) {
	const pageSize = 200
	rows, err := tx.QueryContext(ctx, `SELECT `+issueColumns+` FROM instance_health_issues
 WHERE state='open' AND kind=? AND subject>? ORDER BY subject LIMIT ?`, branchCIKind, after, pageSize)
	if err != nil {
		return nil, "", err
	}
	defer rows.Close()
	out := make([]Issue, 0, pageSize)
	for rows.Next() {
		issue, err := scanIssue(rows)
		if err != nil {
			return nil, "", err
		}
		out = append(out, issue)
	}
	if err := rows.Err(); err != nil {
		return nil, "", err
	}
	next := ""
	if len(out) == pageSize {
		next = out[len(out)-1].Subject
	}
	return out, next, nil
}

// Match the retained health subject, including its bounded hashed spelling
// for long branch names, rather than trying to decode it from issue text.
func watchedBranchHealthSubjects(watches []core.ProjectBranchWatch) string {
	subjects := make([]string, 0)
	for _, watch := range watches {
		for _, branch := range watch.Branches {
			subjects = append(subjects, branchHealthSubject(branchSubject(watch.ProjectID, branch)))
		}
	}
	raw, _ := json.Marshal(subjects)
	return string(raw)
}

func resolveUnwatchedBranchIssues(ctx context.Context, tx *sql.Tx, watches []core.ProjectBranchWatch, unreadable map[string]bool, now time.Time) error {
	// Only the detector's own open project episodes are authoritatively
	// reconciled here. Human reports and unattributed rows are not inferred
	// to be former watches. Keep existing contact occurrence cursors.
	const ownedUnwatched = `state='open' AND kind='branch_ci_failed' AND report_identity=''
 AND EXISTS(SELECT 1 FROM projects p WHERE p.id=substr(subject,1,instr(subject,' ')-1))
 AND instr(subject,' ')<length(subject) AND instr(substr(subject,instr(subject,' ')+1),' ')=0
 AND subject NOT IN (SELECT value FROM json_each(?))
 AND NOT EXISTS(SELECT 1 FROM json_each(?) AS unreadable WHERE unreadable.key=substr(subject,1,instr(subject,' ')-1))`
	subjects := watchedBranchHealthSubjects(watches)
	held, _ := json.Marshal(unreadable)
	_, err := tx.ExecContext(ctx, `WITH expired AS MATERIALIZED (SELECT subject FROM instance_health_issues WHERE `+ownedUnwatched+`)
 DELETE FROM metadata WHERE key IN (SELECT ? || subject FROM expired UNION ALL SELECT ? || subject FROM expired)`,
		subjects, string(held), branchOpeningKey(""), branchOperatorOpeningKey(""))
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `UPDATE instance_health_issues SET state='resolved',resolved_at=?,resolution_note='cleared' WHERE `+ownedUnwatched, stamp(now), subjects, string(held))
	return err
}

func openBranchEpisode(ctx context.Context, tx *sql.Tx, subject string) (Issue, error) {
	issue, err := scanIssue(tx.QueryRowContext(ctx, `SELECT `+issueColumns+` FROM instance_health_issues
 WHERE state='open' AND kind=? AND subject=? AND report_identity=''`, branchCIKind, subject))
	if errors.Is(err, sql.ErrNoRows) {
		return Issue{}, nil
	}
	return issue, err
}

func resolveConfirmedGreenBranch(ctx context.Context, tx *sql.Tx, subject string, now time.Time) error {
	issue, err := openBranchEpisode(ctx, tx, subject)
	if err != nil || issue.ID == "" {
		return err
	}
	return resolve(ctx, tx, issue, stamp(now), "cleared")
}

func openIssues(ctx context.Context, tx *sql.Tx, kind string) ([]Issue, error) {
	rows, err := tx.QueryContext(ctx, `SELECT `+issueColumns+` FROM instance_health_issues WHERE state='open' AND kind=? ORDER BY subject LIMIT 200`, kind)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Issue
	for rows.Next() {
		issue, err := scanIssue(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, issue)
	}
	return out, rows.Err()
}

// observeReported preserves synchronous opening notices for explicit API reports.
func observeReported(ctx context.Context, tx *sql.Tx, ops operators, now time.Time, o observation) error {
	return observe(ctx, tx, now, o, func(issue Issue) (bool, error) {
		return notify(ctx, tx, ops, issue, "open", noticeBody(issue, "issue opened"))
	})
}

func observe(ctx context.Context, tx *sql.Tx, now time.Time, o observation, firstNotice func(Issue) (bool, error)) error {
	at := stamp(now)
	// The caller supplies the storage identity. Explicit reports use the same
	// exact key for the quota, mutation, receipt lookup, and resolution.
	o.detail = short(o.detail, 400)
	var row *sql.Row
	if o.reportIdentity != "" {
		row = tx.QueryRowContext(ctx, `SELECT `+issueColumns+` FROM instance_health_issues WHERE kind=? AND report_identity=? AND state='open'`, o.kind, o.reportIdentity)
	} else {
		row = tx.QueryRowContext(ctx, `SELECT `+issueColumns+` FROM instance_health_issues WHERE kind=? AND subject=? AND report_identity='' AND state='open'`, o.kind, o.subject)
	}
	issue, err := scanIssue(row)
	if errors.Is(err, sql.ErrNoRows) {
		id, err := newIssueID()
		if err != nil {
			return err
		}
		issue = Issue{ID: id, Kind: o.kind, Subject: o.subject, Severity: o.severity, State: "open", FirstSeenAt: at, LastSeenAt: at, Occurrences: 1, Detail: o.detail}
		if firstNotice != nil {
			if sent, err := firstNotice(issue); err != nil {
				return err
			} else if sent {
				issue.NotifiedAt = at
			}
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO instance_health_issues(`+issueColumns+`,clear_pushed_at,report_identity) VALUES(?,?,?,?,?,?,?,?,?,'','',?,0,'','','',?)`, issue.ID, issue.Kind, issue.Subject, issue.Severity, issue.State, issue.FirstSeenAt, issue.LastSeenAt, issue.Occurrences, issue.Detail, issue.NotifiedAt, o.reportIdentity)
		return err
	}
	if err != nil {
		return err
	}
	severity := o.severity
	// Reports and backup failures start at warning and remain critical once escalated
	// for this episode, even if the wall clock moves backward.
	if severity == "warning" && o.escalate > 0 &&
		(issue.Severity == "critical" && (ReportedKinds[o.kind] || o.kind == "backup_local" || o.kind == "backup_offsite") || now.Sub(parse(issue.FirstSeenAt)) > o.escalate) {
		severity = "critical"
	}
	changed := severity != issue.Severity || o.detail != issue.Detail
	if !o.repeat && !changed && now.Sub(parse(issue.LastSeenAt)) < seenWriteInterval {
		return nil
	}
	_, err = tx.ExecContext(ctx, `UPDATE instance_health_issues SET severity=?,detail=?,last_seen_at=?,occurrences=occurrences+1 WHERE id=? AND state='open'`, severity, o.detail, at, issue.ID)
	return err
}

func resolve(ctx context.Context, tx *sql.Tx, issue Issue, at, note string) error {
	_, err := tx.ExecContext(ctx, `UPDATE instance_health_issues SET state='resolved',resolved_at=?,resolution_note=? WHERE id=? AND state='open'`, at, short(note, 400), issue.ID)
	return err
}

// remind sends a late first notice once operators exist, then up to three
// reminders a day apart while an issue stays open.
type healthDelivery uint8

const (
	allDelivery healthDelivery = iota
	nonBranchDelivery
	branchDelivery
)

func (h healthDelivery) where() string {
	switch h {
	case nonBranchDelivery:
		return " AND kind!='branch_ci_failed'"
	case branchDelivery:
		return " AND kind='branch_ci_failed'"
	default:
		return ""
	}
}

func remindFor(ctx context.Context, tx *sql.Tx, ops operators, deliveryNow func() time.Time, startup bool, filter healthDelivery, isolated *[]error, after string, next *string) error {
	if len(ops.workers) == 0 {
		return nil
	}
	cutoff := stamp(deliveryNow().Add(-reminderInterval))
	scope := operatorIssue + filter.where()
	if startup {
		// Passive reports are age-checked and boot has already observed
		// restart issues. Other detectors need a fresh reconciliation.
		scope += ` AND kind IN ('unclean_restart','wake_failed','wake_stuck','controller_fault')`
	}
	var args []any
	if !startup && filter != nonBranchDelivery {
		watches, _, err := core.WatchedBranchRoster(ctx, tx)
		if err != nil {
			return err
		}
		// The watch can change between reconciliation and delivery. Recheck
		// under the writer transaction, before claiming any due notices.
		scope += ` AND (kind!='branch_ci_failed' OR subject IN (SELECT value FROM json_each(?)))`
		args = append(args, watchedBranchHealthSubjects(watches))
	}
	const pageSize = 50
	args = append(args, maxReminders, cutoff, after, pageSize)
	rows, err := tx.QueryContext(ctx, `SELECT `+issueColumns+` FROM instance_health_issues WHERE state='open' AND `+scope+` AND (notified_at='' OR reminders<? AND max(notified_at,last_reminder_at)<=?) AND id>? ORDER BY id LIMIT ?`, args...)
	if err != nil {
		return err
	}
	var due []Issue
	for rows.Next() {
		issue, err := scanIssue(rows)
		if err != nil {
			rows.Close()
			return err
		}
		due = append(due, issue)
	}
	if err = rows.Err(); err != nil {
		rows.Close()
		return err
	}
	if err = rows.Close(); err != nil {
		return err
	}
	// Advance over the whole selected page even if an issue's isolated send
	// fails. A short page wraps for retries on the next scheduled pass.
	*next = ""
	if len(due) == pageSize {
		*next = due[len(due)-1].ID
	}
	for _, issue := range due {
		if _, err = tx.ExecContext(ctx, "SAVEPOINT health_inbox_issue"); err != nil {
			return err
		}
		if err = deliverDueIssue(ctx, tx, ops, issue, deliveryNow); err != nil {
			if ctx.Err() != nil {
				return err
			}
			if _, rollbackErr := tx.ExecContext(ctx, "ROLLBACK TO health_inbox_issue"); rollbackErr != nil {
				return errors.Join(err, rollbackErr)
			}
			// The callback can commit later notices, so BackgroundWrite does not
			// get to classify this isolated storage error.
			var driverErr interface{ Code() int }
			if errors.As(err, &driverErr) || errors.Is(err, sql.ErrTxDone) || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
				err = core.NormalizeStorageError(err)
			}
			*isolated = append(*isolated, fmt.Errorf("health Inbox issue %s: %w", issue.ID, err))
		}
		if _, err = tx.ExecContext(ctx, "RELEASE health_inbox_issue"); err != nil {
			return err
		}
	}
	return nil
}

func deliverDueIssue(ctx context.Context, tx *sql.Tx, ops operators, issue Issue, deliveryNow func() time.Time) error {
	if issue.NotifiedAt == "" {
		sent, err := notify(ctx, tx, ops, issue, "open", noticeBody(issue, "issue opened"))
		if err != nil || !sent {
			return err
		}
		_, err = tx.ExecContext(ctx, `UPDATE instance_health_issues SET notified_at=? WHERE id=?`, stamp(deliveryNow()), issue.ID)
		return err
	}
	n := issue.Reminders + 1
	sent, err := notify(ctx, tx, ops, issue, fmt.Sprintf("reminder:%d", n), noticeBody(issue, fmt.Sprintf("reminder %d of %d, still open", n, maxReminders)))
	if err != nil || !sent {
		return err
	}
	_, err = tx.ExecContext(ctx, `UPDATE instance_health_issues SET reminders=?,last_reminder_at=? WHERE id=?`, n, stamp(deliveryNow()), issue.ID)
	return err
}

// pruneResolved drops old resolved rows in one bounded batch.
func pruneResolved(ctx context.Context, tx *sql.Tx, now time.Time) error {
	_, err := tx.ExecContext(ctx, `DELETE FROM instance_health_issues WHERE id IN (SELECT id FROM instance_health_issues WHERE state='resolved' AND resolved_at<? ORDER BY resolved_at LIMIT 100)`, stamp(now.Add(-resolvedRetention)))
	return err
}
