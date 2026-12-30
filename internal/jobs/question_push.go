package jobs

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/FireController-FireDevOps/FireController/internal/core"
	"github.com/FireController-FireDevOps/FireController/internal/plaintext"
)

const (
	// A notification that can't be sent for an hour is dropped: the question
	// is in the inbox anyway, and a late buzz says nothing new.
	pushGiveUp = time.Hour
	pushRetry  = time.Minute
)

// awayLook is how often questions are checked for a person who lost access.
const awayLook = time.Minute

// QuestionPusher tells people's devices about new questions and replies, and agents about
// questions whose person can no longer answer. The notifications
// to send are saved with the question, so a restart loses none.
type QuestionPusher struct {
	store  *core.Store
	client *http.Client
	report func(error)
	now    func() time.Time
	wake   chan struct{}
}

// NewQuestionPusher takes a client only in tests.
func NewQuestionPusher(store *core.Store, client *http.Client, report func(error)) *QuestionPusher {
	if client == nil {
		client = &http.Client{Timeout: pushTimeout, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	}
	return &QuestionPusher{store: store, client: client, report: report, now: time.Now, wake: make(chan struct{}, 1)}
}

// WithQuestionPusher sends notifications as soon as a question is asked.
func WithQuestionPusher(pusher *QuestionPusher) Option {
	return func(r *registration) { r.pusher = pusher }
}

func (p *QuestionPusher) nudge() {
	if p == nil {
		return
	}
	select {
	case p.wake <- struct{}{}:
	default:
	}
}

// Run sends waiting notifications until ctx ends. It wakes when a question
// is asked, when a failed notification is due again, and once a minute.
func (p *QuestionPusher) Run(ctx context.Context) <-chan struct{} {
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			if err := p.TellAway(ctx); err != nil && ctx.Err() == nil {
				p.report(err)
			}
			next, err := p.SendDue(ctx)
			if ctx.Err() != nil {
				return
			}
			if err != nil {
				p.report(err)
				next = p.now().Add(pushRetry)
			}
			wait := awayLook
			if !next.IsZero() {
				wait = min(wait, max(time.Second, next.Sub(p.now())))
			}
			select {
			case <-ctx.Done():
				return
			case <-p.wake:
			case <-time.After(wait):
			}
		}
	}()
	return done
}

// TellAway tells agents about questions whose person lost access. It only
// writes when there is something to tell.
func (p *QuestionPusher) TellAway(ctx context.Context) error {
	var changed bool
	if err := p.store.BackgroundRead(ctx, func(ctx context.Context, tx *sql.Tx) error {
		return tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM job_questions q WHERE q.state IN ('open','replied') AND coalesce(q.taken_by,q.user_id) IS NOT NULL
			AND NOT EXISTS(SELECT 1 FROM project_archives a WHERE a.project_id=q.project_id)
			AND q.away=`+core.WritableByUserSQL("coalesce(q.taken_by,q.user_id)", "q.project_id")+` AND (q.away=1 OR `+awayReader+` IS NOT NULL))`).Scan(&changed)
	}); err != nil || !changed {
		return err
	}
	return p.store.BackgroundWrite(ctx, tellAwayQuestions)
}

type pushDevice struct {
	id, endpoint, publicKey, authSecret, origin string
	silent                                      bool
}

// pushQueue is where a kind of notification waits, and the column that says what
// each one is about.
type pushQueue struct{ table, subject string }

var (
	questionPushes = pushQueue{"question_pushes", "question_id"}
	replyPushes    = pushQueue{"reply_pushes", "conversation_id"}
)

// where matches one row, as it was when it was read.
func (q pushQueue) where() string {
	return ` WHERE project_id=? AND ` + q.subject + `=? AND device_id=? AND created_at=?`
}

type waitingPush struct {
	// queue holds this push, and subject is what it is about there.
	queue                                                    pushQueue
	project, subject, handle, projectName, worker, text, tag string
	device                                                   pushDevice
	attempts                                                 int
	created                                                  int64
	wanted                                                   bool
	// count is how many questions need the user's answer now.
	count int
}

// SendDue sends what is due and returns when to look again; zero is never.
func (p *QuestionPusher) SendDue(ctx context.Context) (time.Time, error) {
	key, err := p.store.PushKey()
	if err != nil {
		return time.Time{}, err
	}
	for {
		// One at a time, so each is checked right before it leaves.
		var push *waitingPush
		var next sql.NullInt64
		if err := p.store.BackgroundRead(ctx, func(ctx context.Context, tx *sql.Tx) error {
			var err error
			if push, err = readDuePush(ctx, tx, p.now().Unix()); err != nil || push != nil {
				return err
			}
			// Only an idle sender needs a wake time. Read the first entry
			// of each due-date index, ignoring an empty queue.
			return tx.QueryRowContext(ctx, `SELECT min(due_at) FROM (
				SELECT min(due_at) AS due_at FROM question_pushes
				UNION ALL SELECT min(due_at) FROM reply_pushes)`).Scan(&next)
		}); err != nil {
			return time.Time{}, err
		}
		if push == nil {
			if !next.Valid {
				return time.Time{}, nil
			}
			return time.Unix(next.Int64, 0), nil
		}
		var sendErr error
		late := p.now().Unix()-push.created > int64(pushGiveUp.Seconds())
		if push.wanted && !late {
			body, err := pushMessage(*push)
			if err != nil {
				return time.Time{}, err
			}
			sendErr = sendPush(ctx, p.client, key, push.device, body, p.now())
		}
		if sendErr != nil && ctx.Err() != nil {
			return time.Time{}, ctx.Err()
		}
		// Once sent, record it even while shutting down, or it goes twice.
		if err := p.settle(context.WithoutCancel(ctx), *push, sendErr, push.wanted && late); err != nil {
			return time.Time{}, err
		}
		if errors.Is(sendErr, errPushRejected) {
			p.report(sendErr)
		}
	}
}

// settle records one attempt. A notification queued again since it was read is a
// new one and stays.
func (p *QuestionPusher) settle(ctx context.Context, push waitingPush, sendErr error, late bool) error {
	return p.store.BackgroundWrite(ctx, func(ctx context.Context, tx *sql.Tx) error {
		if errors.Is(sendErr, errPushGone) {
			// The device may have subscribed again since, with new keys.
			_, err := tx.ExecContext(ctx, `DELETE FROM user_devices WHERE id=? AND endpoint=? AND public_key=? AND auth_secret=?`, push.device.id, push.device.endpoint, push.device.publicKey, push.device.authSecret)
			return err
		}
		if sendErr != nil && !errors.Is(sendErr, errPushRejected) {
			due := p.now().Add(pushRetry << min(push.attempts, 4)).Unix()
			_, err := tx.ExecContext(ctx, `UPDATE `+push.queue.table+` SET attempts=attempts+1,due_at=?`+push.queue.where(), due, push.project, push.subject, push.device.id, push.created)
			return err
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM `+push.queue.table+push.queue.where(), push.project, push.subject, push.device.id, push.created); err != nil || !push.wanted {
			return err
		}
		failed := ""
		if sendErr != nil || late {
			failed = timestamp()
		}
		_, err := tx.ExecContext(ctx, `UPDATE user_devices SET failed_at=? WHERE id=? AND failed_at<>?`, failed, push.device.id, failed)
		return err
	})
}

// openQuestionsFor counts what the device's person still has to answer, as in
// their inbox.
var openQuestionsFor = `(SELECT count(*) FROM job_questions o WHERE o.state='open' AND ` + questionIsForSQL("o", "d.user_id") + ` AND ` + core.WritableByLoginSQL("d.principal_id", "o.project_id") + `
		 AND NOT EXISTS(SELECT 1 FROM project_archives a WHERE a.project_id=o.project_id))`

// deviceMayReadSQL is true while the login that added device d is still its
// person's and can change the project, which must not be archived.
func deviceMayReadSQL(project string) string {
	return `NOT EXISTS(SELECT 1 FROM project_archives a WHERE a.project_id=` + project + `)
		 AND EXISTS(SELECT 1 FROM user_logins l WHERE l.principal_id=d.principal_id AND l.user_id=d.user_id) AND ` + core.WritableByLoginSQL("d.principal_id", project)
}

// pushColumns are read for either kind, from push p, device d and project j.
var pushColumns = `COALESCE(h.handle,j.id),j.name,d.id,d.endpoint,d.public_key,d.auth_secret,d.origin,d.silent,p.attempts,p.created_at,` + openQuestionsFor

const pushTables = ` p JOIN user_devices d ON d.id=p.device_id JOIN projects j ON j.id=p.project_id LEFT JOIN project_handles h ON h.project_id=j.id`

// readDuePush reads the next notification to send: questions first, then replies.
func readDuePush(ctx context.Context, tx *sql.Tx, now int64) (*waitingPush, error) {
	// A question is only wanted while it needs this person's answer.
	push, err := scanDuePush(ctx, tx, questionPushes, `SELECT p.project_id,p.question_id,p.question_id,w.name,q.question,
		q.state='open' AND `+questionIsForSQL("q", "d.user_id")+` AND `+deviceMayReadSQL("p.project_id")+`,`+pushColumns+`
		FROM question_pushes`+pushTables+` JOIN job_questions q ON q.project_id=p.project_id AND q.id=p.question_id
		JOIN workers w ON w.project_id=q.project_id AND w.id=q.worker_id
		WHERE p.due_at<=? ORDER BY p.due_at,p.created_at LIMIT 1`, now)
	if push != nil || err != nil {
		return push, err
	}
	// The newest reply its person hasn't read. Without one there is no news.
	return scanDuePush(ctx, tx, replyPushes, `SELECT p.project_id,p.conversation_id,coalesce(m.id,''),coalesce(w.name,''),coalesce(m.body,''),
		m.id IS NOT NULL AND o.user_id=d.user_id AND `+deviceMayReadSQL("p.project_id")+`,`+pushColumns+`
		FROM reply_pushes`+pushTables+` JOIN page_question_people o ON o.project_id=p.project_id AND o.conversation_id=p.conversation_id
		LEFT JOIN inbox_messages m ON m.project_id=p.project_id AND m.id=(SELECT n.id FROM page_questions q JOIN page_replies r ON r.project_id=q.project_id AND r.question_id=q.message_id AND r.read=0
		 JOIN inbox_messages n ON n.project_id=r.project_id AND n.id=r.message_id WHERE q.project_id=p.project_id AND q.conversation_id=p.conversation_id ORDER BY n.sequence DESC LIMIT 1)
		LEFT JOIN workers w ON w.project_id=m.project_id AND w.id=m.sender_worker_id
		WHERE p.due_at<=? ORDER BY p.due_at,p.created_at LIMIT 1`, now)
}

func scanDuePush(ctx context.Context, tx *sql.Tx, queue pushQueue, query string, now int64) (*waitingPush, error) {
	push := waitingPush{queue: queue}
	err := tx.QueryRowContext(ctx, query, now).Scan(&push.project, &push.subject, &push.tag, &push.worker, &push.text, &push.wanted, &push.handle, &push.projectName,
		&push.device.id, &push.device.endpoint, &push.device.publicKey, &push.device.authSecret, &push.device.origin, &push.device.silent,
		&push.attempts, &push.created, &push.count)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &push, nil
}

// pushMessage is a declarative message: Safari shows it by itself, sets the
// number on the app's icon and opens the question or conversation in the inbox
// when it is tapped. A reply doesn't count in the number.
func pushMessage(push waitingPush) ([]byte, error) {
	count := strconv.Itoa(push.count)
	did, text := " asks (", push.text
	if push.queue == replyPushes {
		did, text = " replied (", strings.TrimSpace(plaintext.Strip(push.text, true))
	}
	return json.Marshal(map[string]any{
		"web_push": 8030,
		"notification": map[string]any{
			"title":    push.worker + did + push.projectName + ")",
			"body":     shortText(text, 300),
			"navigate": push.device.origin + "/projects/" + url.PathEscape(push.handle) + "/inbox#" + url.PathEscape(push.subject),
			"silent":   push.device.silent,
			// The website finds the notification by this once the question is
			// settled or the reply is read.
			"tag":       push.tag,
			"app_badge": count,
		},
		"app_badge": count,
	})
}

func shortText(text string, limit int) string {
	if len(text) <= limit {
		return text
	}
	for limit > 0 && !utf8.RuneStart(text[limit]) {
		limit--
	}
	return text[:limit] + "…"
}
