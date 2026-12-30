package jobs

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/apiroutes"
	"github.com/FireController-FireDevOps/FireController/internal/core"
	"github.com/FireController-FireDevOps/FireController/internal/inbox"
)

// The person's side of job questions: their profile, their inbox and their
// answers. Only a signed-in browser session acts as a person, and signing in is
// what makes their profile.
const (
	maxUserNameBytes  = 80
	myQuestionsLimit  = 100
	myQuestionsClosed = 50
)

type questionUser struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

func readUser(ctx context.Context, q queryer, query string, args ...any) (*questionUser, error) {
	var user questionUser
	err := q.QueryRowContext(ctx, query, args...).Scan(&user.ID, &user.Name)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &user, nil
}

func readLoginUser(ctx context.Context, q queryer, principal string) (*questionUser, error) {
	return readUser(ctx, q, `SELECT u.id,u.name FROM user_logins l JOIN users u ON u.id=l.user_id WHERE l.principal_id=?`, principal)
}

type myQuestion struct {
	assignee string
	jobQuestion
	HoldUntil     int64  `json:"hold_until,omitempty"`
	Expected      int64  `json:"expected,omitempty"`
	ProjectID     string `json:"project_id"`
	ProjectHandle string `json:"project_handle"`
	ProjectName   string `json:"project_name"`
	JobTitle      string `json:"job_title"`
	JobStatus     string `json:"job_status"`
}

type myQuestionList struct {
	// User is the person signed in, or null before they have done anything.
	User *questionUser `json:"user"`
	// NeedsName is true until they say what agents should call them.
	NeedsName       bool         `json:"needs_name"`
	NeedsAnswer     []myQuestion `json:"needs_answer"`
	WaitingForAgent []myQuestion `json:"waiting_for_agent"`
	Closed          []myQuestion `json:"closed"`
	// Files are the pictures and pages of all these questions.
	Files []jobFile `json:"files,omitempty"`
	// AgentProblems are not questions, so no count includes them.
	AgentProblems []agentProblem `json:"agent_problems"`
	// Replies are the conversations with a reply the person has not read.
	// Nothing counts them or notifies about them.
	Replies     []inbox.PersonReply `json:"replies"`
	RepliesMore bool                `json:"replies_more"`
	// NeedsAnswerCount is exact, while the lists hold the first hundred.
	NeedsAnswerCount int64 `json:"needs_answer_count"`
}

// agentProblem is a job whose agent FireController asked for news and couldn't
// reach, or got no answer from. It shows until the job moves or waits. See
// docs/job-state.md#quiet-work.
type agentProblem struct {
	ProjectID     string `json:"project_id"`
	ProjectHandle string `json:"project_handle"`
	ProjectName   string `json:"project_name"`
	JobID         string `json:"job_id"`
	JobTitle      string `json:"job_title"`
	WorkerID      string `json:"worker_id"`
	WorkerName    string `json:"worker_name"`
	Reason        string `json:"reason"`
	LastMovedAt   string `json:"last_moved_at"`
}

// readAgentProblems finds those jobs for whoever asked for each one, or for
// everyone on the project when that isn't recorded or they have left it.
func readAgentProblems(ctx context.Context, tx *sql.Tx, user string, projects []string) ([]agentProblem, error) {
	allowed, err := json.Marshal(projects)
	if err != nil {
		return nil, err
	}
	rows, err := tx.QueryContext(ctx, `SELECT p.id,COALESCE(h.handle,p.id),p.name,j.id,j.title,w.id,w.name
		FROM jobs j JOIN projects p ON p.id=j.project_id JOIN workers w ON w.project_id=j.project_id AND w.id=j.worker_id
		LEFT JOIN project_handles h ON h.project_id=p.id LEFT JOIN job_requesters r ON r.project_id=j.project_id AND r.job_id=j.id
		WHERE j.project_id IN (SELECT value FROM json_each(?2)) AND j.status='active'
		 AND EXISTS(SELECT 1 FROM job_log l WHERE l.project_id=j.project_id AND l.job_id=j.id AND l.worker_id=j.worker_id AND l.kind IN ('unreachable','no_answer'))
		 AND (r.user_id IS NULL OR r.user_id=?1 OR NOT `+core.WritableByUserSQL("r.user_id", "j.project_id")+`)
		ORDER BY p.id,j.updated_at,j.id`, user, string(allowed))
	if err != nil {
		return nil, err
	}
	var found []agentProblem
	jobs := map[string][]string{}
	for rows.Next() {
		var item agentProblem
		if err := rows.Scan(&item.ProjectID, &item.ProjectHandle, &item.ProjectName, &item.JobID, &item.JobTitle, &item.WorkerID, &item.WorkerName); err != nil {
			rows.Close()
			return nil, err
		}
		found = append(found, item)
		jobs[item.ProjectID] = append(jobs[item.ProjectID], item.JobID)
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return nil, err
	}
	work := map[string]map[string]*jobWork{}
	for project, ids := range jobs {
		if work[project], err = readJobWork(ctx, tx, project, ids, time.Now()); err != nil {
			return nil, err
		}
	}
	out := []agentProblem{}
	for _, item := range found {
		if now := work[item.ProjectID][item.JobID]; now != nil && (now.Reason == "unreachable" || now.Reason == "no_answer") {
			item.Reason, item.LastMovedAt = now.Reason, now.LastMovedAt
			out = append(out, item)
		}
	}
	return out, nil
}

// questionIsForSQL is true for a question that is for this person: theirs since
// they answered it, sent to them, or still for everyone on the project.
func questionIsForSQL(question, user string) string {
	return `coalesce(` + question + `.taken_by,` + question + `.user_id,` + user + `)=` + user
}

// undeliveredAnswer is true for a settled question whose answer has reached
// nobody, so it still waits for an agent.
const undeliveredAnswer = `(q.state='answered' AND j.status<>'completed' AND EXISTS(SELECT 1 FROM job_question_replies r WHERE r.project_id=q.project_id AND r.question_id=q.id AND r.writer='user' AND r.message_id=''))`

var (
	forMe = questionIsForSQL("q", "?1")
	// settledForMe also has what the person answered before the question went to
	// someone else.
	settledForMe = `q.state IN ('answered','withdrawn') AND NOT ` + undeliveredAnswer + ` AND (` + forMe + `
		OR EXISTS(SELECT 1 FROM job_question_replies m WHERE m.project_id=q.project_id AND m.question_id=q.id AND m.writer='user' AND m.user_id=?1))
		AND (?5='' OR (` + momentOf("q.updated_at") + `,q.id)<(?5,?6)) ORDER BY ` + momentOf("q.updated_at") + ` DESC,q.id DESC`
)

func requireUserSession(scope core.Scope) error {
	if !scope.BrowserSession() {
		return core.Fail("browser_session_required", "Only a person signed in to the website can use this.", http.StatusForbidden)
	}
	return nil
}

func myQuestions(store *core.Store) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		scope, err := apiroutes.Authorize(store, r)
		if err == nil {
			err = requireUserSession(scope)
		}
		if err != nil {
			core.WriteError(w, err)
			return
		}
		query, err := core.QueryKeys(r, "invalid_query", "question_id", "view", "cursor")
		if err != nil {
			core.WriteError(w, err)
			return
		}
		only := query.Get("question_id")
		countOnly := query.Get("view") == "count"
		deliveryView := query.Get("view") == "delivery"
		historyView := query.Get("view") == "history"
		preview := deliveryQuestions{Items: []deliveryQuestion{}}
		if query.Has("view") && ((!countOnly && !deliveryView && !historyView) || query.Has("question_id")) || query.Has("cursor") && !historyView {
			core.WriteError(w, core.Fail("invalid_query", "Use view=count, view=delivery or view=history on its own. Only view=history takes a cursor.", http.StatusBadRequest))
			return
		}
		var from questionPosition
		after, err := store.ParseCursor(scope, myQuestionHistoryFilter, query.Get("cursor"))
		if err == nil {
			from, err = from.from(after)
		}
		if err != nil {
			core.WriteError(w, err)
			return
		}
		var history myQuestionHistory
		out := myQuestionList{NeedsAnswer: []myQuestion{}, WaitingForAgent: []myQuestion{}, Closed: []myQuestion{}, AgentProblems: []agentProblem{}, Replies: []inbox.PersonReply{}}
		err = store.ReadBrowserWritableProjects(r, func(ctx context.Context, tx *sql.Tx, projects []string) error {
			var err error
			if out.User, err = readLoginUser(ctx, tx, scope.PrincipalID); err != nil {
				return err
			}
			// Someone new still sees what is for everyone on the project.
			user := ""
			if out.NeedsName = out.User == nil; out.User != nil {
				user = out.User.ID
			}
			if historyView {
				var next string
				if history, next, err = readMyQuestionHistory(ctx, tx, user, projects, from); next != "" {
					history.Cursor = store.Cursor(scope, myQuestionHistoryFilter, next)
				}
				return err
			}
			listed, err := json.Marshal(projects)
			if err != nil {
				return err
			}
			err = tx.QueryRowContext(ctx, `SELECT count(*) FROM job_questions q WHERE q.project_id IN (SELECT value FROM json_each(?2)) AND q.state='open' AND `+questionIsForSQL("q", "?1"),
				user, string(listed)).Scan(&out.NeedsAnswerCount)
			if err != nil || countOnly {
				return err
			}
			if deliveryView {
				preview.Total = out.NeedsAnswerCount
				if preview.Total == 0 || !slices.Contains(projects, scope.ProjectID) {
					return nil
				}
				return readDeliveryQuestions(ctx, tx, scope.ProjectID, user, &preview)
			}
			if out.User != nil {
				if out.NeedsName, err = core.UserNeedsName(ctx, tx, scope.PrincipalID, out.User.Name); err != nil {
					return err
				}
			}
			for _, list := range []struct {
				into  *[]myQuestion
				where string
				limit int
			}{
				{&out.NeedsAnswer, forMe + ` AND q.state='open' ORDER BY q.updated_at,q.id`, myQuestionsLimit},
				{&out.WaitingForAgent, forMe + ` AND (q.state='replied' OR ` + undeliveredAnswer + `) ORDER BY q.updated_at,q.id`, myQuestionsLimit},
				{&out.Closed, settledForMe, myQuestionsClosed},
			} {
				if *list.into, err = readMyQuestions(ctx, tx, user, projects, only, list.where, questionPosition{}, list.limit); err != nil {
					return err
				}
			}
			if out.Files, err = readQuestionFiles(ctx, tx, out.NeedsAnswer, out.WaitingForAgent, out.Closed); err != nil {
				return err
			}
			if only == "" {
				if out.AgentProblems, err = readAgentProblems(ctx, tx, user, projects); err != nil {
					return err
				}
				if out.Replies, out.RepliesMore, err = inbox.PersonReplies(ctx, tx, user, projects); err != nil {
					return err
				}
			}
			return nil
		})
		if err != nil {
			core.WriteError(w, err)
			return
		}
		if historyView {
			core.WriteViewJSON(w, r, history)
			return
		}
		if deliveryView {
			core.WriteJSON(w, http.StatusOK, preview)
			return
		}
		if countOnly {
			core.WriteJSON(w, http.StatusOK, struct {
				Count int64 `json:"needs_answer_count"`
			}{out.NeedsAnswerCount})
			return
		}
		core.WriteViewJSON(w, r, out)
	}
}

func readMyQuestions(ctx context.Context, tx *sql.Tx, user string, projects []string, only, where string, from questionPosition, limit int) ([]myQuestion, error) {
	allowed, err := json.Marshal(projects)
	if err != nil {
		return nil, err
	}
	rows, err := tx.QueryContext(ctx, `SELECT `+questionColumns+`,COALESCE(h.handle,p.id),p.name,j.title,j.status,coalesce(j.worker_id,'')`+questionTables+`
		JOIN jobs j ON j.project_id=q.project_id AND j.id=q.job_id JOIN projects p ON p.id=q.project_id LEFT JOIN project_handles h ON h.project_id=p.id
		WHERE q.project_id IN (SELECT value FROM json_each(?2)) AND (?3='' OR q.id=?3) AND `+where+` LIMIT ?4`, user, string(allowed), only, limit, from.Moment, from.Question)
	if err != nil {
		return nil, err
	}
	out := []myQuestion{}
	for rows.Next() {
		var item myQuestion
		if item.jobQuestion, err = scanQuestion(rows, &item.ProjectHandle, &item.ProjectName, &item.JobTitle, &item.JobStatus, &item.assignee); err != nil {
			rows.Close()
			return nil, err
		}
		item.ProjectID = item.projectID
		out = append(out, item)
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return nil, err
	}
	// The answer follows the assignee, even when someone else asked.
	holds := map[[2]string][2]int64{}
	for i := range out {
		q := &out[i]
		if !q.settled() && q.assignee != "" {
			key := [2]string{q.ProjectID, q.assignee}
			entry, ok := holds[key]
			if !ok {
				entry[0], entry[1] = core.CodexHold(ctx, tx, q.ProjectID, q.assignee)
				holds[key] = entry
			}
			q.HoldUntil, q.Expected = entry[0], entry[1]
		}
		if err := out[i].loadReplies(ctx, tx, openRepliesShown); err != nil {
			return nil, err
		}
	}
	return out, nil
}

type answerRequest struct {
	// ProjectID is the question's project, which can differ from the one open
	// in the browser.
	ProjectID        string `json:"project_id"`
	ExpectedRevision int64  `json:"expected_revision"`
	Option           string `json:"option,omitempty"`
	Reply            string `json:"reply,omitempty"`
}

func answerQuestion(store *core.Store, config registration) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var req answerRequest
		session, key, ok := questionMutation(store, w, r, &req)
		if !ok {
			return
		}
		if err := requireUserSession(session); err != nil {
			core.WriteError(w, err)
			return
		}
		req.Reply = strings.TrimSpace(req.Reply)
		if req.ProjectID == "" || req.ExpectedRevision < 1 || (req.Option == "") == (req.Reply == "") || !validCheckpointText(req.Reply, maxQuestionReplyBytes, false) {
			core.WriteError(w, core.Fail("validation_failed", "Pick one option or write a reply of at most 4 KiB.", http.StatusBadRequest))
			return
		}
		scope, err := store.BrowserProjectWriteScope(r, req.ProjectID)
		if err != nil {
			core.WriteError(w, err)
			return
		}
		id := r.PathValue("question_id")
		result, err := store.Mutate(r.Context(), scope, core.Mutation{Operation: "jobs.question_answer", Target: id, Key: key, Request: req}, func(ctx context.Context, tx *sql.Tx) (any, error) {
			return saveAnswer(ctx, tx, scope, id, req, config)
		})
		if err != nil {
			core.WriteError(w, err)
			return
		}
		core.WriteJSON(w, http.StatusOK, json.RawMessage(result))
	}
}

// saveAnswer saves the reply once, in the transaction that sends it to the
// job's assignee. An option settles the question; a typed reply waits for the
// agent to accept it.
func saveAnswer(ctx context.Context, tx *sql.Tx, scope core.Scope, id string, req answerRequest, config registration) (any, error) {
	user, err := actingUser(ctx, tx, scope)
	if err != nil {
		return nil, err
	}
	q, err := readQuestion(ctx, tx, scope.ProjectID, id)
	if err != nil {
		return nil, err
	}
	if q.settled() {
		return nil, questionSettled()
	}
	if q.userID != "" && q.userID != user.ID {
		return nil, core.Fail("not_your_question", "This question is with "+q.UserName+" now.", http.StatusForbidden)
	}
	if q.Revision != req.ExpectedRevision {
		return nil, questionConflict(q.Revision)
	}
	body, state := req.Reply, questionReplied
	if req.Option != "" {
		found := false
		for _, option := range q.Options {
			found = found || option == req.Option
		}
		if !found {
			return nil, core.Fail("validation_failed", "Pick one of the question's options.", http.StatusBadRequest)
		}
		body, state = req.Option, questionAnswered
	}
	replies, err := readReplies(ctx, tx, scope.ProjectID, id)
	if err != nil {
		return nil, err
	}
	if state == questionReplied && len(replies) >= maxQuestionReplies {
		return nil, core.Fail("too_many_replies", "This question is full. Pick an option, or message the agent instead.", http.StatusConflict)
	}
	at := timestamp()
	sequence, err := addReply(ctx, tx, scope, q, user.ID, body, at)
	if err != nil {
		return nil, err
	}
	// The first answer to a shared question makes it that person's.
	if _, err := tx.ExecContext(ctx, `UPDATE job_questions SET taken_by=?,away=0 WHERE project_id=? AND id=?`, user.ID, scope.ProjectID, id); err != nil {
		return nil, err
	}
	q.userID, q.UserName = user.ID, user.Name
	if err := setQuestionState(ctx, tx, scope, &q, state, "", at); err != nil {
		return nil, err
	}
	j, err := readJob(ctx, tx, scope.ProjectID, q.JobID)
	if err != nil {
		return nil, err
	}
	delivered, err := deliverReply(ctx, tx, scope, q, sequence, user.Name, body, j)
	if err != nil {
		return nil, err
	}
	if q.settled() {
		if err := releaseWait(ctx, tx, scope, q, config, delivered); err != nil {
			return nil, err
		}
	}
	out := questionReceipt{ID: q.ID, JobID: q.JobID, Revision: q.Revision, State: q.State, Outcome: "waiting_for_assignee"}
	if delivered {
		out.Outcome, out.SentToWorkerID = "delivered", j.WorkerID
		if err := tx.QueryRowContext(ctx, `SELECT name FROM workers WHERE project_id=? AND id=?`, scope.ProjectID, j.WorkerID).Scan(&out.SentTo); err != nil {
			return nil, err
		}
	}
	return out, nil
}

type profileRequest struct {
	Name string `json:"name"`
}

// saveProfile changes the name agents see for the person signed in.
func saveProfile(store *core.Store) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var req profileRequest
		scope, key, ok := questionMutation(store, w, r, &req)
		if !ok {
			return
		}
		if err := requireUserSession(scope); err != nil {
			core.WriteError(w, err)
			return
		}
		scope.WorkerID = ""
		req.Name = strings.TrimSpace(req.Name)
		if !validCheckpointText(req.Name, maxUserNameBytes, true) || strings.ContainsAny(req.Name, "\r\n\t") || strings.EqualFold(req.Name, core.Everyone) {
			core.WriteError(w, core.Fail("validation_failed", "Use a name of at most 80 bytes on one line.", http.StatusBadRequest))
			return
		}
		result, err := store.Mutate(r.Context(), scope, core.Mutation{Operation: "users.profile", Target: scope.PrincipalID, Key: key, Request: req}, func(ctx context.Context, tx *sql.Tx) (any, error) {
			user, err := actingUser(ctx, tx, scope)
			if err != nil {
				return nil, err
			}
			taken, err := core.UserNameTaken(ctx, tx, req.Name, user.ID)
			if err != nil {
				return nil, err
			}
			if taken {
				return nil, core.Fail("name_taken", "Someone else already has this name. Agents use it to say who a question is for, so pick another.", http.StatusConflict)
			}
			if _, err := tx.ExecContext(ctx, `UPDATE users SET name=? WHERE id=?`, req.Name, user.ID); err != nil {
				return nil, err
			}
			user.Name = req.Name
			return user, core.AppendEvent(ctx, tx, scope, "project.question_user_changed", user.ID, 1, struct{}{})
		})
		if err != nil {
			core.WriteError(w, err)
			return
		}
		core.WriteJSON(w, http.StatusOK, json.RawMessage(result))
	}
}
