package jobs

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"time"
	"unicode/utf8"

	"github.com/FireController-FireDevOps/FireController/internal/core"
)

const (
	// A notification that can't be sent for an hour is dropped: the question
	// is in the inbox anyway, and a late buzz says nothing new.
	pushGiveUp = time.Hour
	pushRetry  = time.Minute
)

// awayLook is how often questions are checked for a person who lost access.
const awayLook = time.Minute

// QuestionPusher tells people's devices about new questions, and agents about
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

type waitingPush struct {
	project, question, handle, projectName, worker, text string
	device                                               pushDevice
	attempts                                             int
	created                                              int64
	wanted                                               bool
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
			if push, err = readDuePush(ctx, tx, p.now().Unix()); err != nil {
				return err
			}
			return tx.QueryRowContext(ctx, `SELECT min(due_at) FROM question_pushes`).Scan(&next)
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
			_, err := tx.ExecContext(ctx, `UPDATE question_pushes SET attempts=attempts+1,due_at=? WHERE project_id=? AND question_id=? AND device_id=? AND created_at=?`, due, push.project, push.question, push.device.id, push.created)
			return err
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM question_pushes WHERE project_id=? AND question_id=? AND device_id=? AND created_at=?`, push.project, push.question, push.device.id, push.created); err != nil || !push.wanted {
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

func readDuePush(ctx context.Context, tx *sql.Tx, now int64) (*waitingPush, error) {
	var push waitingPush
	// A push is only wanted while the question needs this person's answer and the
	// login that added the device can still change the project.
	err := tx.QueryRowContext(ctx, `SELECT p.project_id,p.question_id,COALESCE(h.handle,j.id),j.name,w.name,q.question,
		d.id,d.endpoint,d.public_key,d.auth_secret,d.origin,d.silent,p.attempts,p.created_at,
		q.state='open' AND `+questionIsForSQL("q", "d.user_id")+` AND NOT EXISTS(SELECT 1 FROM project_archives a WHERE a.project_id=p.project_id)
		 AND EXISTS(SELECT 1 FROM user_logins l WHERE l.principal_id=d.principal_id AND l.user_id=d.user_id) AND `+core.WritableByLoginSQL("d.principal_id", "p.project_id")+`,
		`+openQuestionsFor+`
		FROM question_pushes p JOIN user_devices d ON d.id=p.device_id JOIN job_questions q ON q.project_id=p.project_id AND q.id=p.question_id
		JOIN workers w ON w.project_id=q.project_id AND w.id=q.worker_id JOIN projects j ON j.id=p.project_id LEFT JOIN project_handles h ON h.project_id=j.id
		WHERE p.due_at<=? ORDER BY p.due_at,p.created_at LIMIT 1`, now).Scan(&push.project, &push.question, &push.handle, &push.projectName, &push.worker, &push.text,
		&push.device.id, &push.device.endpoint, &push.device.publicKey, &push.device.authSecret, &push.device.origin, &push.device.silent,
		&push.attempts, &push.created, &push.wanted, &push.count)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &push, nil
}

// pushMessage is a declarative message: Safari shows it by itself, sets the
// number on the app's icon and opens the question in the inbox when it is tapped.
func pushMessage(push waitingPush) ([]byte, error) {
	count := strconv.Itoa(push.count)
	return json.Marshal(map[string]any{
		"web_push": 8030,
		"notification": map[string]any{
			"title":    push.worker + " asks (" + push.projectName + ")",
			"body":     shortText(push.text, 300),
			"navigate": push.device.origin + "/projects/" + url.PathEscape(push.handle) + "/inbox#" + url.PathEscape(push.question),
			"silent":   push.device.silent,
			// The website finds the notification by this once the question is settled.
			"tag":       push.question,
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
