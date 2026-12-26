package reviewexec

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"sync"

	"github.com/FireController-FireDevOps/FireController/internal/core"
	"github.com/FireController-FireDevOps/FireController/internal/inbox"
	"github.com/FireController-FireDevOps/FireController/internal/reviewprovider"
	"github.com/FireController-FireDevOps/FireController/internal/reviews"
	"github.com/FireController-FireDevOps/FireController/internal/settingsmodel"
)

// Automatic enrollment adds open PRs opened by configured GitHub accounts to
// the end of the review queue with the configured rounds, through the
// ordinary queue add. It acts with the authorizer recorded when the rules
// were written, rechecked like automatic review scheduling.

// githubWebFlowID is GitHub's own account, the committer of commits GitHub
// creates and signs for an App or the web interface.
const githubWebFlowID = 19864447

const autoEnrollService = "service-auto-enroll"

type autoEnrollRecord struct {
	Revision                  int64
	Rules                     string
	actor, worker, credential string
	noticeRevision            int64
}

func readAutoEnroll(ctx context.Context, tx *sql.Tx, project string) (autoEnrollRecord, error) {
	var r autoEnrollRecord
	err := tx.QueryRowContext(ctx, `SELECT revision,rules_json,actor_id,worker_id,credential_id,notice_revision FROM review_auto_enroll WHERE project_id=?`, project).
		Scan(&r.Revision, &r.Rules, &r.actor, &r.worker, &r.credential, &r.noticeRevision)
	if errors.Is(err, sql.ErrNoRows) {
		return autoEnrollRecord{}, nil
	}
	if err != nil {
		return autoEnrollRecord{}, err
	}
	if _, perr := settingsmodel.ParseAutoEnrollRules(r.Rules); perr != nil || r.Revision < 1 {
		return autoEnrollRecord{}, &automaticProjectStateError{core.Fail("auto_enroll_unavailable", "The stored automatic enrollment rules are invalid.", 500)}
	}
	return r, nil
}

func readAutoEnrollSetting(ctx context.Context, tx *sql.Tx, project, _ string) (string, bool, int64, error) {
	r, err := readAutoEnroll(ctx, tx, project)
	return r.Rules, r.Rules != "", r.Revision, err
}

// writeAutoEnrollSetting records the rules and, when they are not empty, the
// writer, worker and credential as the authorizer, checked as automatic
// review scheduling checks its authorizer.
func (e *Engine) writeAutoEnrollSetting(ctx context.Context, tx *sql.Tx, scope core.Scope, _ string, value *string, expected int64) (int64, error) {
	old, err := readAutoEnroll(ctx, tx, scope.ProjectID)
	if err != nil {
		return 0, err
	}
	if old.Revision != expected {
		return 0, conflict()
	}
	rules, credential := "", ""
	if value != nil {
		rules = *value
	}
	if _, err := settingsmodel.ParseAutoEnrollRules(rules); err != nil {
		return 0, core.Fail("validation_failed", err.Error(), 400)
	}
	if rules != "" {
		if err := core.CheckActiveWorker(ctx, tx, scope.ProjectID, scope.WorkerID); err != nil {
			return 0, err
		}
		if credential, err = e.store.AuthenticatedCredentialID(ctx, tx, scope); err != nil {
			return 0, err
		}
		allowed, err := schedulingAuthorizerAllowed(ctx, tx, schedulingRecord{Scheduling: Scheduling{ProjectID: scope.ProjectID, AutomaticHosted: true, AuthorizingWorkerID: scope.WorkerID}, actor: scope.PrincipalID, credential: credential})
		if err != nil {
			return 0, err
		}
		if !allowed {
			return 0, core.Fail("forbidden", "A project writer with an active bound worker must authorize automatic enrollment.", 403)
		}
	}
	next := old.Revision + 1
	if _, err = tx.ExecContext(ctx, `INSERT INTO review_auto_enroll(project_id,revision,rules_json,actor_id,worker_id,credential_id,notice_revision,updated_at) VALUES(?,?,?,?,?,?,0,?)
 ON CONFLICT(project_id) DO UPDATE SET revision=excluded.revision,rules_json=excluded.rules_json,actor_id=excluded.actor_id,worker_id=excluded.worker_id,credential_id=excluded.credential_id,notice_revision=0,updated_at=excluded.updated_at`,
		scope.ProjectID, next, rules, scope.PrincipalID, scope.WorkerID, credential, stamp()); err != nil {
		return 0, err
	}
	if err = core.AppendEvent(ctx, tx, scope, "review.auto_enroll_updated", scope.ProjectID, next, map[string]any{"rules": rules}); err != nil {
		return 0, err
	}
	e.autoEnroll.forget(scope.ProjectID)
	return next, nil
}

// autoEnrollNotice tells the setting's reader when automatic enrollment is
// stopped because its recorded authorizer lost access.
func (e *Engine) autoEnrollNotice(ctx context.Context, tx *sql.Tx, project, _ string) (string, error) {
	r, err := readAutoEnroll(ctx, tx, project)
	if err != nil || r.Rules == "" {
		return "", err
	}
	if _, err := e.store.ProjectAutomationScope(ctx, tx, project, r.actor, r.worker, r.credential); err != nil {
		if isClientFailure(err) {
			return autoEnrollStoppedText, nil
		}
		return "", err
	}
	return "", nil
}

const autoEnrollStoppedText = "Stopped: the person who set these rules no longer has project write access or an active worker. Set the rules again to authorize them yourself."

func isClientFailure(err error) bool {
	var failure *core.Error
	return errors.As(err, &failure) && failure.Status >= 400 && failure.Status < 500
}

// autoEnrollState is process-local. After a restart every auto-enrolled PR
// is unchecked until the next pass, so the merge gate holds it meanwhile.
type autoEnrollState struct {
	mu       sync.Mutex
	verified map[string]map[int64]string
	wake     chan struct{}
}

func newAutoEnrollState() autoEnrollState {
	return autoEnrollState{verified: map[string]map[int64]string{}, wake: make(chan struct{}, 1)}
}

func (e *Engine) wakeAutoEnroll() {
	select {
	case e.autoEnroll.wake <- struct{}{}:
	default:
	}
}

// AutoEnrollWake fires after the automatic enrollment rules change.
func (e *Engine) AutoEnrollWake() <-chan struct{} { return e.autoEnroll.wake }

func (s *autoEnrollState) forget(project string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.verified, project)
}

func (s *autoEnrollState) set(project string, number int64, head string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.verified[project] == nil {
		s.verified[project] = map[int64]string{}
	}
	s.verified[project][number] = head
}

func (s *autoEnrollState) checked(project string, number int64, head string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return head != "" && s.verified[project][number] == head
}

// AutoEnrollSource is the GitHub read side of one automatic enrollment pass.
type AutoEnrollSource interface {
	Repository(context.Context, int64) (reviewprovider.Repository, error)
	OpenMergeGatePulls(context.Context, reviewprovider.Repository) ([]reviewprovider.MergeGatePull, error)
	PullCommits(context.Context, reviewprovider.Repository, int64, string) ([]reviewprovider.PullCommit, error)
}

// autoEnrolled is a PR this feature added, read from its queue-add receipts.
type autoEnrolled struct {
	rule       settingsmodel.AutoEnrollRule
	unreviewed bool // every channel the rule closed is still closed
	closed     bool // GitHub closed it without merging
	retired    bool
}

const autoEnrollKeyPrefix = "auto-enroll:"

// Restrict receipt history to the requested PRs before reading round state.
// A limit on the entire project's receipts can hide a later addition.
func autoEnrollAuthors(ctx context.Context, tx *sql.Tx, project string, pulls []int64) (map[int64]int64, error) {
	rows, err := tx.QueryContext(ctx, `SELECT key FROM receipts WHERE project_id=? AND operation='reviews.queue.add'
 AND key GLOB 'auto-enroll:*' AND CAST(substr(key,?) AS INTEGER) IN (SELECT value FROM json_each(?))`, project, len(autoEnrollKeyPrefix)+1, encoded(pulls))
	if err != nil {
		return nil, err
	}
	numbers := map[int64]int64{}
	for rows.Next() {
		var key string
		if err = rows.Scan(&key); err != nil {
			rows.Close()
			return nil, err
		}
		number, author, ok := parseAutoEnrollKey(key)
		if ok {
			numbers[number] = author
		}
	}
	if err = errors.Join(rows.Err(), rows.Close()); err != nil {
		return nil, err
	}
	return numbers, nil
}

func autoEnrolledPulls(ctx context.Context, tx *sql.Tx, project string, rules []settingsmodel.AutoEnrollRule, queue []int64) (map[int64]autoEnrolled, error) {
	numbers, err := autoEnrollAuthors(ctx, tx, project, queue)
	if err != nil {
		return nil, err
	}
	out := make(map[int64]autoEnrolled, len(numbers))
	for number, author := range numbers {
		p, err := autoEnrollStatus(ctx, tx, project, number, author, rules)
		if err != nil {
			return nil, err
		}
		if err = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM review_current_retired WHERE project_id=? AND number=?)`, project, number).Scan(&p.retired); err != nil {
			return nil, err
		}
		var state string
		err = tx.QueryRowContext(ctx, `SELECT v.state FROM review_current_pulls c
 JOIN review_pull_memberships m ON m.project_id=c.project_id AND m.number=c.number AND m.start_revision=c.start_revision
 JOIN review_pull_versions v ON v.project_id=m.project_id AND v.number=m.number AND v.version_revision=m.version_revision
 WHERE c.project_id=? AND c.number=?`, project, number).Scan(&state)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return nil, err
		}
		p.closed = state == "closed"
		out[number] = p
	}
	return out, nil
}

// Rules govern new additions. Editing one cannot release an already
// enrolled PR whose lanes are both still closed from the author check.
func autoEnrollStatus(ctx context.Context, tx *sql.Tx, project string, number, author int64, rules []settingsmodel.AutoEnrollRule) (autoEnrolled, error) {
	rule, found := settingsmodel.AutoEnrollRuleFor(rules, author)
	cli, err := readRoundRecord(ctx, tx, project, number, "cli")
	if err != nil {
		return autoEnrolled{}, err
	}
	hosted, err := readRoundRecord(ctx, tx, project, number, "hosted")
	if err != nil {
		return autoEnrolled{}, err
	}
	if !found || cli.Closed && hosted.Closed {
		closed := settingsmodel.AutoEnrollRound{Closed: true}
		rule.AuthorID = author
		rule.Rounds = map[string]settingsmodel.AutoEnrollRound{"cli": closed, "hosted": closed}
	}
	wantCLI, wantHosted := rule.Rounds["cli"].Closed, rule.Rounds["hosted"].Closed
	unreviewed := (wantCLI || wantHosted) && (!wantCLI || cli.Closed) && (!wantHosted || hosted.Closed)
	return autoEnrolled{rule: rule, unreviewed: unreviewed}, nil
}

// autoEnrollKey names the queue-add receipt: PR number and author id, so the
// PRs this feature added are known after a restart.
func autoEnrollKey(number, author int64) string {
	return autoEnrollKeyPrefix + strconv.FormatInt(number, 10) + ":" + strconv.FormatInt(author, 10)
}

func parseAutoEnrollKey(key string) (number, author int64, ok bool) {
	var n, a int64
	if _, err := fmt.Sscanf(key, autoEnrollKeyPrefix+"%d:%d", &n, &a); err != nil || n < 1 || a < 1 || autoEnrollKey(n, a) != key {
		return 0, 0, false
	}
	return n, a, true
}

// AutoEnrolledUnreviewed reports whether this feature added the PR and every
// lane its rule closed is still closed: the PR is on the queue for its merge
// check only, so it is not waiting for review and its owner owes nothing yet.
func AutoEnrolledUnreviewed(ctx context.Context, tx *sql.Tx, project string, number int64) (bool, error) {
	authors, err := autoEnrollAuthors(ctx, tx, project, []int64{number})
	if err != nil || authors[number] == 0 {
		return false, err
	}
	r, err := readAutoEnroll(ctx, tx, project)
	if err != nil {
		return false, err
	}
	rules, _ := settingsmodel.ParseAutoEnrollRules(r.Rules)
	p, err := autoEnrollStatus(ctx, tx, project, number, authors[number], rules)
	return p.unreviewed, err
}

// autoEnrollHold reports whether an auto-enrolled PR that still passes
// without review has a head whose commits are not yet checked. A failed read
// holds: the gate never passes on an unknown.
func (e *Engine) autoEnrollHold(ctx context.Context, tx *sql.Tx, project string, number int64, head string) (bool, error) {
	unreviewed, err := AutoEnrolledUnreviewed(ctx, tx, project, number)
	if err != nil {
		return true, err
	}
	return unreviewed && !e.autoEnroll.checked(project, number, head), nil
}

// AutoEnrollPass adds matching open PRs, checks the commits of PRs it added
// that still pass without review, and retires those GitHub closed unmerged.
// Checking continues after the rules are cleared or the authorizer loses
// access; only the writes stop, so an added PR is never passed unchecked.
func (e *Engine) AutoEnrollPass(ctx context.Context, project string, sources func(string) AutoEnrollSource) error {
	var (
		record     autoEnrollRecord
		rules      []settingsmodel.AutoEnrollRule
		config     Configuration
		repoID     int64
		known      map[int64]bool
		added      map[int64]autoEnrolled
		scope      core.Scope
		authorized bool
	)
	err := e.readAdmission(ctx, func(ctx context.Context, tx *sql.Tx) error {
		var err error
		if record, err = readAutoEnroll(ctx, tx, project); err != nil {
			return err
		}
		rules, _ = settingsmodel.ParseAutoEnrollRules(record.Rules)
		if len(rules) > 0 {
			scope, err = e.store.ProjectAutomationScope(ctx, tx, project, record.actor, record.worker, record.credential)
			if err != nil && !isClientFailure(err) {
				return err
			}
			authorized = err == nil
		}
		if config, _, err = readConfiguration(ctx, tx, project); err != nil {
			return err
		}
		if added, err = autoEnrolledPulls(ctx, tx, project, rules, config.Queue); err != nil {
			return err
		}
		if err = tx.QueryRowContext(ctx, `SELECT github_repository_id FROM projects WHERE id=?`, project).Scan(&repoID); err != nil {
			return err
		}
		known, err = knownQueuePulls(ctx, tx, project)
		return err
	})
	if err != nil {
		return err
	}
	pending := false
	for _, p := range added {
		pending = pending || p.unreviewed && !p.closed && !p.retired
	}
	if len(rules) == 0 && !pending {
		e.autoEnroll.forget(project)
		return nil
	}
	var errs []error
	if len(rules) > 0 && !authorized {
		errs = append(errs, e.noticeAutoEnrollStopped(ctx, project, record.Revision))
	}
	source := sources(config.CapabilityID)
	if source == nil {
		return errors.Join(append(errs, errors.New("automatic enrollment source reader is unavailable"))...)
	}
	repo, err := source.Repository(ctx, repoID)
	if err != nil {
		return errors.Join(append(errs, err)...)
	}
	pulls, err := source.OpenMergeGatePulls(ctx, repo)
	if err != nil {
		return errors.Join(append(errs, err)...)
	}
	for _, pull := range pulls {
		if rule, ok := settingsmodel.AutoEnrollRuleFor(rules, pull.AuthorID); ok && !known[pull.Number] {
			if authorized {
				// The commits are checked next pass; the gate holds it meanwhile.
				errs = append(errs, e.autoEnrollAdd(ctx, scope, record.Revision, pull.Number, rule))
			}
			continue
		}
		p, ours := added[pull.Number]
		if !ours || !p.unreviewed || e.autoEnroll.checked(project, pull.Number, pull.HeadSHA) {
			continue
		}
		commits, err := source.PullCommits(ctx, repo, pull.Number, pull.HeadSHA)
		if err != nil {
			// An unknown is never a pass: the gate keeps holding this head.
			errs = append(errs, err)
			continue
		}
		if pull.AuthorID != p.rule.AuthorID {
			commits = nil
		}
		if foreign := foreignCommit(commits, p.rule.AuthorID, pull.HeadSHA); foreign != "" {
			if authorized {
				errs = append(errs, e.autoEnrollReview(ctx, scope, record.Revision, pull, p.rule, foreign))
			}
			continue
		}
		e.autoEnroll.set(project, pull.Number, pull.HeadSHA)
	}
	open := make(map[int64]bool, len(pulls))
	for _, pull := range pulls {
		open[pull.Number] = true
	}
	for number, p := range added {
		if authorized && p.closed && !p.retired && !open[number] {
			errs = append(errs, e.autoEnrollRetire(ctx, scope, record.Revision, number))
		}
	}
	return errors.Join(errs...)
}

// foreignCommit returns the first commit not made by the author: unsigned, or
// authored by someone else, or committed by anyone but the author or GitHub.
func foreignCommit(commits []reviewprovider.PullCommit, author int64, head string) string {
	if len(commits) == 0 {
		return head
	}
	for _, c := range commits {
		if !c.Verified || c.AuthorID != author || c.CommitterID != author && c.CommitterID != githubWebFlowID {
			return c.SHA
		}
	}
	return ""
}

// knownQueuePulls lists every PR the queue has a record of, including
// retired ones, so a PR removed by hand is never added back.
func knownQueuePulls(ctx context.Context, tx *sql.Tx, project string) (map[int64]bool, error) {
	rows, err := tx.QueryContext(ctx, `SELECT number FROM review_current_pulls WHERE project_id=? UNION SELECT number FROM review_current_retired WHERE project_id=?`, project, project)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	known := map[int64]bool{}
	for rows.Next() {
		var n int64
		if err = rows.Scan(&n); err != nil {
			return nil, err
		}
		known[n] = true
	}
	return known, rows.Err()
}

func checkAutoEnrollRevision(ctx context.Context, tx *sql.Tx, project string, revision int64) error {
	current, err := readAutoEnroll(ctx, tx, project)
	if err != nil {
		return err
	}
	if current.Revision != revision {
		return conflict()
	}
	return nil
}

func (e *Engine) autoEnrollAdd(ctx context.Context, scope core.Scope, rulesRevision, number int64, rule settingsmodel.AutoEnrollRule) error {
	revision, err := e.currentConfigurationRevision(ctx, scope.ProjectID)
	if err != nil {
		return err
	}
	rounds := map[string]QueueAddRound{}
	for channel, r := range rule.Rounds {
		rounds[channel] = QueueAddRound{Minimum: r.Minimum, Maximum: r.Maximum, Closed: r.Closed}
	}
	_, err = e.ChangeQueue(ctx, scope, autoEnrollKey(number, rule.AuthorID), "add", QueueChange{rulesRevision: rulesRevision, ExpectedConfigurationRevision: revision, PullNumber: number, Rounds: rounds})
	return err
}

func (e *Engine) autoEnrollRetire(ctx context.Context, scope core.Scope, rulesRevision, number int64) error {
	revision, err := e.currentConfigurationRevision(ctx, scope.ProjectID)
	if err != nil {
		return err
	}
	_, err = e.ChangeQueue(ctx, scope, "auto-enroll-closed:"+strconv.FormatInt(number, 10), "remove", QueueChange{rulesRevision: rulesRevision, ExpectedConfigurationRevision: revision, PullNumber: number, Reason: "defunct"})
	return err
}

// autoEnrollReview turns on the project's normal enrollment rounds for every
// channel the rule closed, and tells the PR's follower why.
// A partial grant would make the next pass consider the PR reviewed and
// never finish the remaining lane or notify its follower.
func (e *Engine) autoEnrollReview(ctx context.Context, scope core.Scope, revision int64, pull reviewprovider.MergeGatePull, rule settingsmodel.AutoEnrollRule, foreign string) error {
	login := rule.Login
	if login == "" {
		login = "account " + strconv.FormatInt(rule.AuthorID, 10)
	}
	body := fmt.Sprintf("PR #%d is being reviewed because it now has a commit (%s) that %s did not make. It was opened by %s and added to the queue without reviews; a commit from anyone else, including an Update branch click, turns its normal reviews on.", pull.Number, foreign[:12], login, login)
	key := fmt.Sprintf("auto-enroll-review:%d:%s", pull.Number, pull.HeadSHA)
	_, err := e.store.Mutate(ctx, scope, core.Mutation{Operation: "reviews.auto_enroll.review", Target: strconv.FormatInt(pull.Number, 10), Key: key, Request: foreign}, func(ctx context.Context, tx *sql.Tx) (any, error) {
		if err := checkAutoEnrollRevision(ctx, tx, scope.ProjectID, revision); err != nil {
			return nil, err
		}
		config, _, err := readConfiguration(ctx, tx, scope.ProjectID)
		if err != nil {
			return nil, err
		}
		if !slices.Contains(config.Queue, pull.Number) {
			return nil, conflict()
		}
		effective, err := enrollmentRoundDefaults(ctx, tx, scope.ProjectID)
		if err != nil {
			return nil, err
		}
		defaults := applyEnrollmentTiers(effective.Fallback, effective.Tiers, enrollmentFileCount(ctx, tx, scope.ProjectID, pull.Number))
		for _, channel := range []string{"cli", "hosted"} {
			if !rule.Rounds[channel].Closed {
				continue
			}
			before, err := readRoundRecord(ctx, tx, scope.ProjectID, pull.Number, channel)
			if err != nil {
				return nil, err
			}
			if !before.Closed {
				return nil, conflict()
			}
			bounds := defaults.CLI
			if channel == "hosted" {
				bounds = defaults.Hosted
			}
			input, err := normalizeRoundControlRequest(RoundControlRequest{ExpectedRevision: &before.Revision, Action: "grant", Minimum: &bounds.Minimum, Maximum: &bounds.Maximum})
			if err != nil {
				return nil, err
			}
			if _, _, err = e.applyRoundControl(ctx, tx, scope, pull.Number, channel, input); err != nil {
				return nil, err
			}
			after, err := readRoundRecord(ctx, tx, scope.ProjectID, pull.Number, channel)
			if err != nil {
				return nil, err
			}
			if err = notifyRoundChange(ctx, tx, scope, pull.Number, channel, before, after); err != nil {
				return nil, err
			}
		}
		notice := core.Scope{ProjectID: scope.ProjectID, PrincipalID: autoEnrollService}
		err = reviews.PublishFollowerNotice(ctx, tx, notice, pull.Number, "auto-enroll-review:"+strconv.FormatInt(pull.Number, 10)+":"+foreign, body)
		return Receipt{ID: scope.ProjectID, State: "granted", Revision: revision}, err
	})
	if err == nil {
		e.wakeMergeGate()
	}
	return err
}

// noticeAutoEnrollStopped tells the project coordinator once per rules revision
// that automatic enrollment stopped because its authorizer lost access.
func (e *Engine) noticeAutoEnrollStopped(ctx context.Context, project string, revision int64) error {
	return e.store.BackgroundWrite(ctx, func(ctx context.Context, tx *sql.Tx) error {
		r, err := readAutoEnroll(ctx, tx, project)
		if err != nil || r.Revision != revision || r.noticeRevision == revision {
			return err
		}
		if _, err = tx.ExecContext(ctx, `UPDATE review_auto_enroll SET notice_revision=? WHERE project_id=? AND revision=?`, revision, project, revision); err != nil {
			return err
		}
		worker, err := inbox.RoleHolder(ctx, tx, project, inbox.RoleCoordinator)
		if err != nil {
			return err
		}
		key := "auto-enroll-stopped:" + project + ":" + strconv.FormatInt(revision, 10)
		body := "Automatic queueing (" + settingsmodel.AutoEnroll + ") stopped: the person who set its rules no longer has project write access or an active worker. Set the rules again to resume."
		if worker == "" {
			// Nobody in the project holds the coordinator role: operations
			// hears instead, so the alert does not disappear.
			var name string
			if err = tx.QueryRowContext(ctx, `SELECT name FROM projects WHERE id=?`, project).Scan(&name); err != nil {
				return err
			}
			return inbox.NotifyOperators(ctx, tx, autoEnrollService, key,
				fmt.Sprintf("Project %s (%s) has no coordinator, so nobody there was told. %s Ask a manager of that project to set a coordinator (project_role_set, CLI: fc roles set coordinator WORKER).", name, project, body))
		}
		notice := core.Scope{ProjectID: project, PrincipalID: autoEnrollService}
		_, err = inbox.PublishControllerMessage(ctx, tx, notice, key, worker, body)
		return err
	})
}

func (e *Engine) currentConfigurationRevision(ctx context.Context, project string) (int64, error) {
	var revision int64
	err := e.readAdmission(ctx, func(ctx context.Context, tx *sql.Tx) error {
		var err error
		_, revision, err = readConfiguration(ctx, tx, project)
		return err
	})
	return revision, err
}

// AutoEnrollProjects lists projects with automatic enrollment rules.
func (e *Engine) AutoEnrollProjects(ctx context.Context) ([]string, error) {
	var out []string
	err := e.readAdmission(ctx, func(ctx context.Context, tx *sql.Tx) error {
		rows, err := tx.QueryContext(ctx, `SELECT project_id FROM review_auto_enroll ORDER BY project_id LIMIT 1000`)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var id string
			if err = rows.Scan(&id); err != nil {
				return err
			}
			out = append(out, id)
		}
		return rows.Err()
	})
	return out, err
}
