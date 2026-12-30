package jobs

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/apiroutes"
	"github.com/FireController-FireDevOps/FireController/internal/core"
)

const (
	// questionPageBytes ends a page of answers early, so long texts stay whole
	// and a reader still gets a size it can take in.
	questionPageBytes = 256 << 10
	// momentLayout is what momentOf makes of a stored time.
	momentLayout = "2006-01-02T15:04:05.000000000Z"
)

// questionAnswer is one answer a person gave with what they were asked, or a
// question nobody has answered since it was last asked.
type questionAnswer struct {
	QuestionID string `json:"question_id"`
	JobID      string `json:"job_id"`
	JobTitle   string `json:"job_title"`
	JobStatus  string `json:"job_status"`
	WorkerID   string `json:"worker_id"`
	WorkerName string `json:"worker_name"`
	// State is the question's state now, not when this answer was given.
	State    string `json:"state"`
	AskedAt  string `json:"asked_at"`
	Question string `json:"question"`
	Detail   string `json:"detail"`
	// FollowUp is what the agent last asked on the same question before this answer.
	FollowUp    string   `json:"follow_up,omitempty"`
	FollowUpAt  string   `json:"follow_up_at,omitempty"`
	Options     []string `json:"options"`
	Recommended string   `json:"recommended"`
	// HeldStep is the step that waits. It is empty when the whole job waits.
	HeldStep string `json:"held_step"`
	// UserID and UserName are who answered. Without an answer they are who the
	// question is with, and empty is everyone on the project.
	UserID     string `json:"user_id"`
	UserName   string `json:"user_name"`
	Answer     string `json:"answer"`
	AnsweredAt string `json:"answered_at,omitempty"`
	// AsRecommended compares the exact texts. It is left out when there was no
	// recommendation or there is no answer.
	AsRecommended  *bool  `json:"as_recommended,omitempty"`
	WithdrawReason string `json:"withdraw_reason,omitempty"`
}

type questionAnswerPage struct {
	Items   []questionAnswer `json:"items"`
	Cursor  string           `json:"cursor,omitempty"`
	HasMore bool             `json:"has_more"`
}

// questionPosition is a place in a list of questions, newest first.
type questionPosition struct {
	Moment, Question string
	Reply            int64
}

func (s questionPosition) from(after string) (questionPosition, error) {
	if after != "" && json.Unmarshal([]byte(after), &s) != nil {
		return s, core.Fail("invalid_cursor", "Use a cursor from this list of questions.", http.StatusBadRequest)
	}
	return s, nil
}

func (s questionPosition) text() string {
	text, _ := json.Marshal(s)
	return string(text)
}

// questionAnswersQuery has a row for each answer, and one for each question that
// an agent was the last to say something on, or that was sent to someone new.
var questionAnswersQuery = `WITH asked(question_id,reply,at,user_id,answer) AS (
	SELECT r.question_id,r.sequence,r.created_at,r.user_id,r.body FROM job_question_replies r WHERE r.project_id=?1 AND r.writer='user'
	UNION ALL SELECT q.id,0,CASE q.state WHEN 'open' THEN q.updated_at ELSE coalesce(l.created_at,q.created_at) END,'',''
		FROM job_questions q LEFT JOIN job_question_replies l ON l.sequence=(SELECT max(sequence) FROM job_question_replies WHERE project_id=q.project_id AND question_id=q.id)
		WHERE q.project_id=?1 AND (q.state='open' OR l.writer IS NOT 'user')
), ordered AS (SELECT ` + momentOf("at") + ` AS moment,* FROM asked)
SELECT o.moment,o.reply,o.at,o.answer,q.id,j.id,j.title,j.status,w.id,w.name,q.state,q.created_at,q.question,q.detail,q.options_json,q.recommended,q.held_step,q.withdraw_reason,
	coalesce(u.id,''),coalesce(u.name,''),coalesce(f.body,''),coalesce(f.created_at,'')
FROM ordered o JOIN job_questions q ON q.project_id=?1 AND q.id=o.question_id
	JOIN jobs j ON j.project_id=q.project_id AND j.id=q.job_id JOIN workers w ON w.project_id=q.project_id AND w.id=q.worker_id
	LEFT JOIN users u ON u.id=CASE WHEN o.reply>0 THEN o.user_id ELSE coalesce(q.taken_by,q.user_id) END
	LEFT JOIN job_question_replies f ON f.sequence=(SELECT max(sequence) FROM job_question_replies WHERE project_id=q.project_id AND question_id=q.id AND writer='worker' AND (o.reply=0 OR sequence<o.reply))
WHERE (?2='' OR o.reply>0 AND o.user_id=?2) AND (?3='' OR q.job_id=?3) AND (?4='' OR o.moment>=?4) AND (?5='' OR q.state=?5)
	AND (?6='' OR (o.moment,q.id,o.reply)<(?6,?7,?8))
ORDER BY o.moment DESC,q.id DESC,o.reply DESC LIMIT ?9`

// listQuestions lists what people were asked and answered across the project,
// newest first, finished jobs included.
func listQuestions(store *core.Store) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		scope, err := apiroutes.Authorize(store, r)
		if err != nil {
			core.WriteError(w, err)
			return
		}
		query, err := core.QueryKeys(r, "invalid_query", "person", "job_id", "since", "state", "limit", "cursor")
		if err != nil {
			core.WriteError(w, err)
			return
		}
		limit, err := core.PageLimit(r)
		if err != nil {
			core.WriteError(w, err)
			return
		}
		person, job, state := strings.TrimSpace(query.Get("person")), query.Get("job_id"), query.Get("state")
		if !validPerson(person) {
			core.WriteError(w, invalidPerson("person"))
			return
		}
		if state != "" && !slices.Contains([]string{questionOpen, questionReplied, questionAnswered, questionWithdrawn}, state) {
			core.WriteError(w, core.Fail("validation_failed", "state takes open, replied, answered or withdrawn.", http.StatusBadRequest))
			return
		}
		since := ""
		if value := query.Get("since"); value != "" {
			at, err := time.Parse(time.RFC3339Nano, value)
			if err != nil {
				core.WriteError(w, core.Fail("validation_failed", "since takes a time such as 2026-12-31T00:00:00Z.", http.StatusBadRequest))
				return
			}
			since = at.UTC().Format(momentLayout)
		}
		selected, _ := json.Marshal([]string{person, job, since, state})
		filter := "job-questions:" + scope.ProjectID + ":" + string(selected)
		after, err := store.ParseCursor(scope, filter, query.Get("cursor"))
		var from questionPosition
		if err == nil {
			from, err = from.from(after)
		}
		if err != nil {
			core.WriteError(w, err)
			return
		}
		page := questionAnswerPage{Items: []questionAnswer{}}
		var last questionPosition
		err = store.Read(r.Context(), scope, func(ctx context.Context, tx *sql.Tx) error {
			if job != "" {
				if _, err := readJob(ctx, tx, scope.ProjectID, job); err != nil {
					return err
				}
			}
			user := ""
			if person != "" {
				var err error
				if user, err = findRespondent(ctx, tx, scope.ProjectID, person); err != nil {
					return err
				}
			}
			rows, err := tx.QueryContext(ctx, questionAnswersQuery, scope.ProjectID, user, job, since, state, from.Moment, from.Question, from.Reply, limit+1)
			if err != nil {
				return err
			}
			defer rows.Close()
			size := 0
			for rows.Next() {
				var item questionAnswer
				var position questionPosition
				var at, options string
				if err := rows.Scan(&position.Moment, &position.Reply, &at, &item.Answer, &item.QuestionID, &item.JobID, &item.JobTitle, &item.JobStatus, &item.WorkerID, &item.WorkerName,
					&item.State, &item.AskedAt, &item.Question, &item.Detail, &options, &item.Recommended, &item.HeldStep, &item.WithdrawReason,
					&item.UserID, &item.UserName, &item.FollowUp, &item.FollowUpAt); err != nil {
					return err
				}
				if json.Unmarshal([]byte(options), &item.Options) != nil || item.Options == nil {
					return core.Fail("storage_unavailable", "A stored job question is unavailable.", http.StatusInternalServerError)
				}
				if position.Reply > 0 {
					item.AnsweredAt = at
					if item.Recommended != "" {
						item.AsRecommended = new(item.Answer == item.Recommended)
					}
				}
				encoded, err := json.Marshal(item)
				if err != nil {
					return err
				}
				size += len(encoded)
				if len(page.Items) == limit || len(page.Items) > 0 && size > questionPageBytes {
					page.HasMore = true
					break
				}
				position.Question = item.QuestionID
				last = position
				page.Items = append(page.Items, item)
			}
			return rows.Err()
		})
		if err != nil {
			core.WriteError(w, err)
			return
		}
		if page.HasMore {
			page.Cursor = store.Cursor(scope, filter, last.text())
		}
		core.WriteJSON(w, http.StatusOK, page)
	}
}

// findRespondent finds someone who answered a question here, also when they have
// left the project, else someone on it.
func findRespondent(ctx context.Context, tx *sql.Tx, project, wanted string) (string, error) {
	user, err := readUser(ctx, tx, `SELECT u.id,u.name FROM users u WHERE (u.id=?2 OR lower(u.name)=lower(?2))
		AND EXISTS(SELECT 1 FROM job_question_replies r WHERE r.project_id=?1 AND r.user_id=u.id) ORDER BY u.id<>?2 LIMIT 1`, project, wanted)
	if err != nil {
		return "", err
	}
	if user == nil {
		if user, err = findPerson(ctx, tx, project, wanted); err != nil {
			return "", err
		}
	}
	return user.ID, nil
}

// myQuestionHistory is a page of the person's own settled questions.
type myQuestionHistory struct {
	Items []myQuestion `json:"items"`
	// Files are the pictures and pages of these questions.
	Files   []jobFile `json:"files,omitempty"`
	Cursor  string    `json:"cursor,omitempty"`
	HasMore bool      `json:"has_more"`
}

const myQuestionHistoryFilter = "my-question-history"

func readMyQuestionHistory(ctx context.Context, tx *sql.Tx, user string, projects []string, from questionPosition) (page myQuestionHistory, next string, err error) {
	if page.Items, err = readMyQuestions(ctx, tx, user, projects, "", settledForMe, from, myQuestionsClosed+1); err != nil {
		return page, "", err
	}
	if page.HasMore = len(page.Items) > myQuestionsClosed; page.HasMore {
		page.Items = page.Items[:myQuestionsClosed]
		last := page.Items[myQuestionsClosed-1]
		at, err := time.Parse(time.RFC3339Nano, last.UpdatedAt)
		if err != nil {
			return page, "", err
		}
		next = questionPosition{Moment: at.UTC().Format(momentLayout), Question: last.ID}.text()
	}
	page.Files, err = readQuestionFiles(ctx, tx, page.Items)
	return page, next, err
}
