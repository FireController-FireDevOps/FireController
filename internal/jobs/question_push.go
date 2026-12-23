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
	"github.com/FireController-FireDevOps/FireController/internal/opvars"
)

const (
	pushBatch = 20
	// A notification that can't be sent for an hour is dropped: the question
	// is in the inbox anyway, and a late buzz says nothing new.
	pushGiveUp = time.Hour
	pushRetry  = time.Minute
)

// QuestionPusher tells a user's devices about new questions. The notifications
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

// Run sends waiting notifications until ctx ends. It sleeps until a question
// is asked, or until a failed notification is due again.
func (p *QuestionPusher) Run(ctx context.Context) <-chan struct{} {
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			next, err := p.SendDue(ctx)
			if ctx.Err() != nil {
				return
			}
			if err != nil {
				p.report(err)
				next = p.now().Add(pushRetry)
			}
			var retry <-chan time.Time
			if !next.IsZero() {
				retry = time.After(max(time.Second, next.Sub(p.now())))
			}
			select {
			case <-ctx.Done():
				return
			case <-p.wake:
			case <-retry:
			}
		}
	}()
	return done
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
		var waiting []waitingPush
		var next sql.NullInt64
		var quiet time.Time
		if err := p.store.BackgroundRead(ctx, func(ctx context.Context, tx *sql.Tx) error {
			var err error
			if waiting, err = readDuePushes(ctx, tx, p.now().Unix()); err != nil {
				return err
			}
			if quiet, err = opvars.QuietEnd(ctx, tx); err != nil {
				return err
			}
			return tx.QueryRowContext(ctx, `SELECT min(due_at) FROM question_pushes`).Scan(&next)
		}); err != nil {
			return time.Time{}, err
		}
		if len(waiting) == 0 {
			if !next.Valid {
				return time.Time{}, nil
			}
			return time.Unix(next.Int64, 0), nil
		}
		// Quiet time holds what is due. Looking again each minute notices when
		// the user ends it early.
		if now := p.now(); now.Before(quiet) {
			return minTime(quiet, now.Add(pushRetry)), nil
		}
		for _, push := range waiting {
			var sendErr error
			// Time spent held doesn't count towards giving up.
			late := p.now().Unix()-max(push.created, quiet.Unix()) > int64(pushGiveUp.Seconds())
			if push.wanted && !late {
				body, err := pushMessage(push)
				if err != nil {
					return time.Time{}, err
				}
				sendErr = sendPush(ctx, p.client, key, push.device, body, p.now())
			}
			if sendErr != nil && ctx.Err() != nil {
				return time.Time{}, ctx.Err()
			}
			// Once sent, record it even while shutting down, or it goes twice.
			if err := p.settle(context.WithoutCancel(ctx), push, sendErr, push.wanted && late); err != nil {
				return time.Time{}, err
			}
			if errors.Is(sendErr, errPushRejected) {
				p.report(sendErr)
			}
		}
	}
}

func minTime(a, b time.Time) time.Time {
	if a.Before(b) {
		return a
	}
	return b
}

func (p *QuestionPusher) settle(ctx context.Context, push waitingPush, sendErr error, late bool) error {
	return p.store.BackgroundWrite(ctx, func(ctx context.Context, tx *sql.Tx) error {
		if errors.Is(sendErr, errPushGone) {
			_, err := tx.ExecContext(ctx, `DELETE FROM user_devices WHERE id=? AND endpoint=?`, push.device.id, push.device.endpoint)
			return err
		}
		if sendErr != nil && !errors.Is(sendErr, errPushRejected) {
			due := p.now().Add(pushRetry << min(push.attempts, 4)).Unix()
			_, err := tx.ExecContext(ctx, `UPDATE question_pushes SET attempts=attempts+1,due_at=? WHERE project_id=? AND question_id=? AND device_id=?`, due, push.project, push.question, push.device.id)
			return err
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM question_pushes WHERE project_id=? AND question_id=? AND device_id=?`, push.project, push.question, push.device.id); err != nil || !push.wanted {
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

// openQuestionsFor counts what the user still has to answer, as in their inbox.
const openQuestionsFor = `(SELECT count(*) FROM job_questions o WHERE o.user_id=q.user_id AND o.state='open' AND NOT EXISTS(SELECT 1 FROM project_archives a WHERE a.project_id=o.project_id))`

func readDuePushes(ctx context.Context, tx *sql.Tx, now int64) ([]waitingPush, error) {
	// A push is only wanted while the question needs the same user's answer and
	// the login that added the device can still read the project.
	rows, err := tx.QueryContext(ctx, `SELECT p.project_id,p.question_id,COALESCE(h.handle,j.id),j.name,w.name,q.question,
		d.id,d.endpoint,d.public_key,d.auth_secret,d.origin,d.silent,p.attempts,p.created_at,
		q.state='open' AND q.user_id=d.user_id AND NOT EXISTS(SELECT 1 FROM project_archives a WHERE a.project_id=p.project_id)
		 AND EXISTS(SELECT 1 FROM user_logins l JOIN credentials c ON c.principal_id=l.principal_id WHERE l.principal_id=d.principal_id AND l.user_id=d.user_id AND c.revoked=0
		  AND (c.is_admin=1 OR EXISTS(SELECT 1 FROM grants g WHERE g.credential_id=c.id AND g.project_id=p.project_id AND g.can_read=1))),
		`+openQuestionsFor+`
		FROM question_pushes p JOIN user_devices d ON d.id=p.device_id JOIN job_questions q ON q.project_id=p.project_id AND q.id=p.question_id
		JOIN workers w ON w.project_id=q.project_id AND w.id=q.worker_id JOIN projects j ON j.id=p.project_id LEFT JOIN project_handles h ON h.project_id=j.id
		WHERE p.due_at<=? ORDER BY p.due_at,p.created_at LIMIT ?`, now, pushBatch)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []waitingPush
	for rows.Next() {
		var push waitingPush
		if err := rows.Scan(&push.project, &push.question, &push.handle, &push.projectName, &push.worker, &push.text,
			&push.device.id, &push.device.endpoint, &push.device.publicKey, &push.device.authSecret, &push.device.origin, &push.device.silent,
			&push.attempts, &push.created, &push.wanted, &push.count); err != nil {
			return nil, err
		}
		out = append(out, push)
	}
	return out, rows.Err()
}

// pushMessage is a declarative message: Safari shows it by itself, sets the
// number on the app's icon and opens the inbox when it is tapped.
func pushMessage(push waitingPush) ([]byte, error) {
	count := strconv.Itoa(push.count)
	return json.Marshal(map[string]any{
		"web_push": 8030,
		"notification": map[string]any{
			"title":     push.worker + " asks (" + push.projectName + ")",
			"body":      shortText(push.text, 300),
			"navigate":  push.device.origin + "/projects/" + url.PathEscape(push.handle) + "/inbox",
			"silent":    push.device.silent,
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
