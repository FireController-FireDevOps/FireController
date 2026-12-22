package jobs

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"strings"

	"github.com/FireController-FireDevOps/FireController/internal/apiroutes"
	"github.com/FireController-FireDevOps/FireController/internal/core"
)

// The user's side of job questions: who they are, their inbox and their
// answers. Only a signed-in browser session acts as the user, through the user
// its login is linked to.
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

func readProjectUser(ctx context.Context, q queryer, project string) (*questionUser, error) {
	return readUser(ctx, q, `SELECT u.id,u.name FROM project_users p JOIN users u ON u.id=p.user_id WHERE p.project_id=?`, project)
}

func readLoginUser(ctx context.Context, q queryer, principal string) (*questionUser, error) {
	return readUser(ctx, q, `SELECT u.id,u.name FROM user_logins l JOIN users u ON u.id=l.user_id WHERE l.principal_id=?`, principal)
}

type myQuestion struct {
	jobQuestion
	ProjectID     string `json:"project_id"`
	ProjectHandle string `json:"project_handle"`
	ProjectName   string `json:"project_name"`
	JobTitle      string `json:"job_title"`
	JobStatus     string `json:"job_status"`
}

type myQuestionList struct {
	// User is the person this login is linked to.
	User *questionUser `json:"user"`
	// ProjectUser gets this project's questions.
	ProjectUser     *questionUser `json:"project_user"`
	NeedsAnswer     []myQuestion  `json:"needs_answer"`
	WaitingForAgent []myQuestion  `json:"waiting_for_agent"`
	Closed          []myQuestion  `json:"closed"`
	// Elsewhere counts questions that need an answer in projects outside this
	// sign-in's list, which holds at most eight.
	Elsewhere int64 `json:"elsewhere"`
}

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
		if err == nil {
			_, err = core.QueryKeys(r, "invalid_query", "question_id")
		}
		if err != nil {
			core.WriteError(w, err)
			return
		}
		only := r.URL.Query().Get("question_id")
		session, err := store.CurrentBrowserSession(r)
		if err != nil {
			core.WriteError(w, err)
			return
		}
		projects := []string{scope.ProjectID}
		if session.Projects != nil {
			for _, project := range *session.Projects {
				if project.ID != scope.ProjectID {
					projects = append(projects, project.ID)
				}
			}
		}
		out := myQuestionList{NeedsAnswer: []myQuestion{}, WaitingForAgent: []myQuestion{}, Closed: []myQuestion{}}
		err = store.Read(r.Context(), scope, func(ctx context.Context, tx *sql.Tx) error {
			var err error
			if out.ProjectUser, err = readProjectUser(ctx, tx, scope.ProjectID); err != nil {
				return err
			}
			if out.User, err = readLoginUser(ctx, tx, scope.PrincipalID); err != nil || out.User == nil {
				return err
			}
			// A settled question still waits for an agent while its answer has
			// reached nobody.
			const undelivered = `(q.state='answered' AND j.status<>'completed' AND EXISTS(SELECT 1 FROM job_question_replies r WHERE r.project_id=q.project_id AND r.question_id=q.id AND r.writer='user' AND r.message_id=''))`
			for _, list := range []struct {
				into  *[]myQuestion
				where string
				limit int
			}{
				{&out.NeedsAnswer, `q.state='open' ORDER BY q.updated_at,q.id`, myQuestionsLimit},
				{&out.WaitingForAgent, `(q.state='replied' OR ` + undelivered + `) ORDER BY q.updated_at,q.id`, myQuestionsLimit},
				{&out.Closed, `q.state IN ('answered','withdrawn') AND NOT ` + undelivered + ` ORDER BY q.updated_at DESC,q.id`, myQuestionsClosed},
			} {
				if *list.into, err = readMyQuestions(ctx, tx, out.User.ID, projects, only, list.where, list.limit); err != nil {
					return err
				}
			}
			listed, err := json.Marshal(projects)
			if err != nil {
				return err
			}
			return tx.QueryRowContext(ctx, `SELECT count(*) FROM job_questions q WHERE q.user_id=? AND q.state='open' AND q.project_id NOT IN (SELECT value FROM json_each(?))
				AND NOT EXISTS(SELECT 1 FROM project_archives a WHERE a.project_id=q.project_id)`, out.User.ID, string(listed)).Scan(&out.Elsewhere)
		})
		if err != nil {
			core.WriteError(w, err)
			return
		}
		core.WriteJSON(w, http.StatusOK, out)
	}
}

func readMyQuestions(ctx context.Context, tx *sql.Tx, user string, projects []string, only, where string, limit int) ([]myQuestion, error) {
	allowed, err := json.Marshal(projects)
	if err != nil {
		return nil, err
	}
	rows, err := tx.QueryContext(ctx, `SELECT `+questionColumns+`,COALESCE(h.handle,p.id),p.name,j.title,j.status`+questionTables+`
		JOIN jobs j ON j.project_id=q.project_id AND j.id=q.job_id JOIN projects p ON p.id=q.project_id LEFT JOIN project_handles h ON h.project_id=p.id
		WHERE q.user_id=? AND q.project_id IN (SELECT value FROM json_each(?)) AND (?3='' OR q.id=?3)
		AND NOT EXISTS(SELECT 1 FROM project_archives a WHERE a.project_id=q.project_id) AND `+where+` LIMIT ?4`, user, string(allowed), only, limit)
	if err != nil {
		return nil, err
	}
	out := []myQuestion{}
	for rows.Next() {
		var item myQuestion
		if item.jobQuestion, err = scanQuestion(rows, &item.ProjectHandle, &item.ProjectName, &item.JobTitle, &item.JobStatus); err != nil {
			rows.Close()
			return nil, err
		}
		item.ProjectID = item.projectID
		out = append(out, item)
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return nil, err
	}
	for i := range out {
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
	user, err := readLoginUser(ctx, tx, scope.PrincipalID)
	if err != nil {
		return nil, err
	}
	q, err := readQuestion(ctx, tx, scope.ProjectID, id)
	if err != nil {
		return nil, err
	}
	if user == nil || user.ID != q.userID {
		return nil, core.Fail("not_your_question", "This question is for "+q.UserName+".", http.StatusForbidden)
	}
	if q.settled() {
		return nil, questionSettled()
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
	if err := setQuestionState(ctx, tx, scope, &q, state, "", at); err != nil {
		return nil, err
	}
	j, err := readJob(ctx, tx, scope.ProjectID, q.JobID)
	if err != nil {
		return nil, err
	}
	delivered, err := deliverReply(ctx, tx, scope, q, sequence, body, j)
	if err != nil {
		return nil, err
	}
	if q.settled() {
		if err := releaseWait(ctx, tx, scope, q, config, delivered); err != nil {
			return nil, err
		}
	}
	outcome := "delivered"
	if !delivered {
		outcome = "waiting_for_assignee"
	}
	return questionReceipt{ID: q.ID, JobID: q.JobID, Revision: q.Revision, State: q.State, Outcome: outcome}, nil
}

type questionUserRequest struct {
	// Name is needed the first time a login is used.
	Name string `json:"name,omitempty"`
	// SamePerson links this login to the user the project already has.
	SamePerson bool `json:"same_person,omitempty"`
}

// setQuestionUser sends the project's questions to the person signed in.
func setQuestionUser(store *core.Store) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var req questionUserRequest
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
		if !validCheckpointText(req.Name, maxUserNameBytes, false) || strings.ContainsAny(req.Name, "\r\n\t") || req.SamePerson && req.Name != "" {
			core.WriteError(w, core.Fail("validation_failed", "Use a name of at most 80 bytes on one line.", http.StatusBadRequest))
			return
		}
		result, err := store.Mutate(r.Context(), scope, core.Mutation{Operation: "projects.question_user", Target: scope.ProjectID, Key: key, Request: req}, func(ctx context.Context, tx *sql.Tx) (any, error) {
			return saveQuestionUser(ctx, tx, scope, req)
		})
		if err != nil {
			core.WriteError(w, err)
			return
		}
		core.WriteJSON(w, http.StatusOK, json.RawMessage(result))
	}
}

func saveQuestionUser(ctx context.Context, tx *sql.Tx, scope core.Scope, req questionUserRequest) (any, error) {
	at := timestamp()
	user, err := readLoginUser(ctx, tx, scope.PrincipalID)
	if err != nil {
		return nil, err
	}
	current, err := readProjectUser(ctx, tx, scope.ProjectID)
	if err != nil {
		return nil, err
	}
	link := user == nil
	switch {
	case req.SamePerson && current == nil:
		return nil, core.Fail("no_project_user", "This project has no user yet. Give your name instead.", http.StatusConflict)
	case req.SamePerson && user != nil && user.ID != current.ID:
		return nil, core.Fail("login_already_linked", "This login already belongs to "+user.Name+".", http.StatusConflict)
	case req.SamePerson:
		user = current
	case user == nil && req.Name == "":
		return nil, core.Fail("validation_failed", "Give the name agents should see.", http.StatusBadRequest)
	case user == nil:
		user = &questionUser{ID: core.NewID("user"), Name: req.Name}
		if _, err := tx.ExecContext(ctx, `INSERT INTO users(id,name,created_at,actor_id) VALUES(?,?,?,?)`, user.ID, user.Name, at, scope.PrincipalID); err != nil {
			return nil, err
		}
	}
	if link {
		if _, err := tx.ExecContext(ctx, `INSERT INTO user_logins(principal_id,user_id,linked_at) VALUES(?,?,?)`, scope.PrincipalID, user.ID, at); err != nil {
			return nil, err
		}
	}
	if current == nil || current.ID != user.ID {
		if _, err := tx.ExecContext(ctx, `INSERT INTO project_users(project_id,user_id,set_at,actor_id) VALUES(?,?,?,?)
			ON CONFLICT(project_id) DO UPDATE SET user_id=excluded.user_id,set_at=excluded.set_at,actor_id=excluded.actor_id`, scope.ProjectID, user.ID, at, scope.PrincipalID); err != nil {
			return nil, err
		}
		// Unsettled questions move to the person who now answers for the project.
		if _, err := tx.ExecContext(ctx, `UPDATE job_questions SET user_id=? WHERE project_id=? AND state IN ('open','replied')`, user.ID, scope.ProjectID); err != nil {
			return nil, err
		}
	}
	if err := core.AppendEvent(ctx, tx, scope, "project.question_user_changed", user.ID, 1, struct{}{}); err != nil {
		return nil, err
	}
	return user, nil
}
