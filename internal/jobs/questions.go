package jobs

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/FireController-FireDevOps/FireController/internal/apiroutes"
	"github.com/FireController-FireDevOps/FireController/internal/core"
	"github.com/FireController-FireDevOps/FireController/internal/inbox"
	"github.com/FireController-FireDevOps/FireController/internal/jobblocker"
)

// A job question is a question an agent asks the user on a job. It holds one
// named step or the whole job until it is settled. See docs/job-questions.md.
const (
	questionOpen      = "open"      // needs the user's answer
	questionReplied   = "replied"   // the agent has a typed reply to accept
	questionAnswered  = "answered"  // settled
	questionWithdrawn = "withdrawn" // the agent no longer needs it

	maxQuestionBytes       = 1000
	maxQuestionDetailBytes = 4 << 10
	maxQuestionStepBytes   = 500
	maxQuestionOptionBytes = 300
	maxQuestionOptions     = 4
	maxQuestionReplyBytes  = 4 << 10
	maxOpenQuestions       = 5
	maxFollowUps           = 10
	maxQuestionReplies     = 20
	// A job read carries only the newest questions and replies, so a long
	// exchange can't push it past the 1 MiB clients accept.
	closedQuestionsShown = 5
	openRepliesShown     = 6
	closedRepliesShown   = 3

	questionEvent = "job.question_changed"
)

// jobQuestionsHeader asks for questions on a job read. Older clients refuse
// fields they don't know, so they are only sent when asked for.
const jobQuestionsHeader = "X-FC-Job-Questions"

func wantsJobQuestions(r *http.Request) bool { return r.Header.Get(jobQuestionsHeader) == "1" }

func registerQuestions(mux apiroutes.Registrar, store *core.Store, config registration) {
	apiroutes.Client(mux).HandleFunc("POST /api/v1/projects/{project_id}/jobs/{job_id}/questions", askQuestion(store, config))
	apiroutes.Client(mux).HandleFunc("PATCH /api/v1/projects/{project_id}/jobs/{job_id}/questions/{question_id}", updateQuestion(store, config))
	apiroutes.Client(mux).HandleFunc("GET /api/v1/projects/{project_id}/job-questions", listQuestions(store))
	apiroutes.Private(mux).HandleFunc("GET /api/v1/projects/{project_id}/my-questions", myQuestions(store))
	apiroutes.Private(mux).HandleFunc("POST /api/v1/projects/{project_id}/my-questions/{question_id}/answers", answerQuestion(store, config))
	apiroutes.Private(mux).HandleFunc("POST /api/v1/projects/{project_id}/my-profile", saveProfile(store))
	apiroutes.Client(mux).HandleFunc("GET /api/v1/projects/{project_id}/people", snapshotRead(store, listPeople))
	apiroutes.Private(mux).HandleFunc("GET /api/v1/projects/{project_id}/question-devices", listQuestionDevices(store))
	apiroutes.Private(mux).HandleFunc("POST /api/v1/projects/{project_id}/question-devices", saveQuestionDevice(store))
	apiroutes.Private(mux).HandleFunc("POST /api/v1/projects/{project_id}/question-devices/{device_id}/remove", removeQuestionDevice(store))
}

type questionReply struct {
	Writer    string `json:"writer"`
	Name      string `json:"name"`
	Body      string `json:"body"`
	CreatedAt string `json:"created_at"`
	Delivered bool   `json:"delivered"`
	// UserID is the person who wrote it. Names can change hands.
	UserID string `json:"user_id,omitempty"`
}

type jobQuestion struct {
	ID         string `json:"id"`
	JobID      string `json:"job_id"`
	WorkerID   string `json:"worker_id"`
	WorkerName string `json:"worker_name"`
	// UserName is who the question is with now: the person who answered it, else
	// who it was sent to. Empty is everyone on the project.
	UserName    string   `json:"user_name"`
	Question    string   `json:"question"`
	Detail      string   `json:"detail"`
	Options     []string `json:"options"`
	Recommended string   `json:"recommended"`
	// HeldStep is the step that waits. It is empty when the whole job waits.
	HeldStep       string          `json:"held_step"`
	BlockerID      string          `json:"blocker_id"`
	State          string          `json:"state"`
	WithdrawReason string          `json:"withdraw_reason"`
	Revision       int64           `json:"revision"`
	CreatedAt      string          `json:"created_at"`
	UpdatedAt      string          `json:"updated_at"`
	Replies        []questionReply `json:"replies"`
	// EarlierReplies counts older replies this read leaves out.
	EarlierReplies int `json:"earlier_replies"`
	projectID      string
	userID         string
}

func (q jobQuestion) settled() bool {
	return q.State == questionAnswered || q.State == questionWithdrawn
}

type questionReceipt struct {
	ID       string `json:"id"`
	JobID    string `json:"job_id"`
	Revision int64  `json:"revision"`
	State    string `json:"state"`
	Outcome  string `json:"outcome"`
	// SentTo is the agent that got a person's answer. Only an answer has it.
	SentTo         string `json:"sent_to,omitempty"`
	SentToWorkerID string `json:"sent_to_worker_id,omitempty"`
}

// questionWait is the question's own change to its job's linked wait.
type questionWait struct {
	blockerID string
	// assigneeTold means the assignee already knows, from the answer message
	// or because it made the change, so no ready notice follows.
	assigneeTold bool
}

const questionColumns = `q.project_id,q.id,q.job_id,q.worker_id,w.name,coalesce(u.id,''),coalesce(u.name,''),q.question,q.detail,q.options_json,q.recommended,q.held_step,q.blocker_id,q.state,q.withdraw_reason,q.revision,q.created_at,q.updated_at`

const questionTables = ` FROM job_questions q JOIN workers w ON w.project_id=q.project_id AND w.id=q.worker_id LEFT JOIN users u ON u.id=coalesce(q.taken_by,q.user_id) `

func scanQuestion(row interface{ Scan(...any) error }, extra ...any) (jobQuestion, error) {
	q := jobQuestion{Replies: []questionReply{}}
	var options string
	if err := row.Scan(append([]any{&q.projectID, &q.ID, &q.JobID, &q.WorkerID, &q.WorkerName, &q.userID, &q.UserName, &q.Question, &q.Detail, &options, &q.Recommended,
		&q.HeldStep, &q.BlockerID, &q.State, &q.WithdrawReason, &q.Revision, &q.CreatedAt, &q.UpdatedAt}, extra...)...); err != nil {
		return q, err
	}
	if err := json.Unmarshal([]byte(options), &q.Options); err != nil || q.Options == nil {
		return q, core.Fail("storage_unavailable", "A stored job question is unavailable.", 500)
	}
	return q, nil
}

func readQuestion(ctx context.Context, tx *sql.Tx, project, id string) (jobQuestion, error) {
	q, err := scanQuestion(tx.QueryRowContext(ctx, `SELECT `+questionColumns+questionTables+`WHERE q.project_id=? AND q.id=?`, project, id))
	if errors.Is(err, sql.ErrNoRows) {
		return q, core.Fail("not_found", "The question was not found.", http.StatusNotFound)
	}
	return q, err
}

// readReplies returns a question's replies, oldest first.
func readReplies(ctx context.Context, tx *sql.Tx, project, question string) ([]questionReply, error) {
	rows, err := tx.QueryContext(ctx, `SELECT r.writer,COALESCE(u.name,w.name,''),r.body,r.created_at,r.message_id<>'' OR r.writer='worker',r.user_id
		FROM job_question_replies r LEFT JOIN users u ON u.id=r.user_id LEFT JOIN workers w ON w.project_id=r.project_id AND w.id=r.worker_id
		WHERE r.project_id=? AND r.question_id=? ORDER BY r.sequence`, project, question)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []questionReply{}
	for rows.Next() {
		var reply questionReply
		if err := rows.Scan(&reply.Writer, &reply.Name, &reply.Body, &reply.CreatedAt, &reply.Delivered, &reply.UserID); err != nil {
			return nil, err
		}
		out = append(out, reply)
	}
	return out, rows.Err()
}

// loadReplies sets the question's newest replies, at most limit of them.
func (q *jobQuestion) loadReplies(ctx context.Context, tx *sql.Tx, limit int) error {
	replies, err := readReplies(ctx, tx, q.projectID, q.ID)
	if err != nil {
		return err
	}
	q.EarlierReplies = max(0, len(replies)-limit)
	q.Replies = replies[q.EarlierReplies:]
	return nil
}

// readJobQuestions returns every unsettled question on a job and the newest
// settled ones, oldest first.
func readJobQuestions(ctx context.Context, tx *sql.Tx, project, job string) (*[]jobQuestion, error) {
	rows, err := tx.QueryContext(ctx, `SELECT `+questionColumns+questionTables+`WHERE q.project_id=?1 AND q.job_id=?2 AND (q.state IN ('open','replied')
		OR q.id IN (SELECT id FROM job_questions WHERE project_id=?1 AND job_id=?2 AND state IN ('answered','withdrawn') ORDER BY updated_at DESC,id LIMIT ?3))
		ORDER BY q.created_at,q.id`, project, job, closedQuestionsShown)
	if err != nil {
		return nil, err
	}
	out := []jobQuestion{}
	for rows.Next() {
		q, err := scanQuestion(rows)
		if err != nil {
			rows.Close()
			return nil, err
		}
		out = append(out, q)
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return nil, err
	}
	for i := range out {
		shown := openRepliesShown
		if out[i].settled() {
			shown = closedRepliesShown
		}
		if err := out[i].loadReplies(ctx, tx, shown); err != nil {
			return nil, err
		}
	}
	return &out, nil
}

func checkNoOpenQuestions(ctx context.Context, tx *sql.Tx, project, job string) error {
	var id string
	err := tx.QueryRowContext(ctx, `SELECT id FROM job_questions WHERE project_id=? AND job_id=? AND state IN ('open','replied') ORDER BY created_at LIMIT 1`, project, job).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	return core.Fail("question_unsettled", "Question "+id+" on this job is not settled. Accept its answer, or withdraw it with a reason, before completing the job.", http.StatusConflict)
}

func addReply(ctx context.Context, tx *sql.Tx, scope core.Scope, q jobQuestion, user, body, at string) (int64, error) {
	writer := "worker"
	if user != "" {
		writer = "user"
	}
	result, err := tx.ExecContext(ctx, `INSERT INTO job_question_replies(project_id,question_id,writer,user_id,worker_id,actor_id,body,message_id,created_at) VALUES(?,?,?,?,?,?,?,'',?)`,
		q.projectID, q.ID, writer, user, scope.WorkerID, scope.PrincipalID, body, at)
	if err != nil {
		return 0, err
	}
	return result.LastInsertId()
}

// setQuestionState saves the question's new state and tells open pages.
func setQuestionState(ctx context.Context, tx *sql.Tx, scope core.Scope, q *jobQuestion, state, reason, at string) error {
	q.State, q.WithdrawReason, q.UpdatedAt = state, reason, at
	q.Revision++
	if _, err := tx.ExecContext(ctx, `UPDATE job_questions SET state=?,withdraw_reason=?,revision=?,updated_at=? WHERE project_id=? AND id=?`,
		state, reason, q.Revision, at, q.projectID, q.ID); err != nil {
		return err
	}
	return questionChanged(ctx, tx, scope, *q)
}

func questionChanged(ctx context.Context, tx *sql.Tx, scope core.Scope, q jobQuestion) error {
	return core.AppendEvent(ctx, tx, scope, questionEvent, q.JobID, q.Revision, map[string]string{"question_id": q.ID, "state": q.State})
}

// releaseWait clears the wait a settled whole-job question holds.
func releaseWait(ctx context.Context, tx *sql.Tx, scope core.Scope, q jobQuestion, config registration, assigneeTold bool) error {
	if q.BlockerID == "" {
		return nil
	}
	j, err := readJob(ctx, tx, q.projectID, q.JobID)
	if err != nil {
		return err
	}
	_, err = applyJobChange(ctx, tx, scope, q.JobID, editRequest{ExpectedRevision: j.Revision,
		ClearBlocker: &jobblocker.Clear{ID: q.BlockerID}, question: &questionWait{blockerID: q.BlockerID, assigneeTold: assigneeTold}},
		config, &jobblocker.Resolution{Outcome: "question_" + q.State, Evidence: q.ID})
	return err
}

// afterAnswer says what the assignee can do once its question is settled. The
// question's own wait may not be cleared yet, so it isn't counted.
func afterAnswer(ctx context.Context, tx *sql.Tx, q jobQuestion, status string) (string, error) {
	switch status {
	case "completed":
		return "The job is already completed, so nothing is waiting for it.", nil
	case "parked":
		return "The job is parked, so this does not start it again.", nil
	}
	var others int
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM job_typed_blockers WHERE project_id=? AND job_id=? AND id<>?`, q.projectID, q.JobID, q.BlockerID).Scan(&others); err != nil {
		return "", err
	}
	if others > 0 {
		return "The job still waits for something else, so check its blockers first.", nil
	}
	return "Carry on with it.", nil
}

// deliverReply sends one user reply to the job's assignee. It returns false,
// and leaves the reply waiting for the next assignee, when nobody can get it.
func deliverReply(ctx context.Context, tx *sql.Tx, scope core.Scope, q jobQuestion, sequence int64, person, body string, j job) (bool, error) {
	if j.WorkerID == "" {
		return false, nil
	}
	held := "The whole job was waiting for this."
	if q.HeldStep != "" {
		held = "The step that was waiting: " + q.HeldStep
	}
	var next string
	switch q.State {
	case questionAnswered:
		after, err := afterAnswer(ctx, tx, q, j.Status)
		if err != nil {
			return false, err
		}
		next = fmt.Sprintf("This settles the question. %s %s", held, after)
	case questionOpen:
		// Someone asked a follow-up before this reply reached an assignee.
		next = held + " It keeps waiting: a follow-up was asked since, and nobody has answered that yet."
	case questionReplied:
		next = fmt.Sprintf("%s It keeps waiting until you accept this answer.\nIf it answers the question, accept it with job_question_update (action accept, expected_revision %d). If not, ask a follow-up with the same tool.", held, q.Revision)
	}
	message, err := inbox.PublishControllerMessage(ctx, tx, scope, fmt.Sprintf("job-question:%s:%d", q.ID, sequence), j.WorkerID,
		fmt.Sprintf("%s answered a question on job %s (%s).\n\nQuestion %s: %s\n\nAnswer: %s\n\n%s", person, q.JobID, j.Title, q.ID, q.Question, body, next))
	if err != nil || message == "" {
		return false, err
	}
	_, err = tx.ExecContext(ctx, `UPDATE job_question_replies SET message_id=? WHERE sequence=?`, message, sequence)
	return err == nil, err
}

// deliverPendingReplies gives a job's new assignee the replies nobody got.
func deliverPendingReplies(ctx context.Context, tx *sql.Tx, scope core.Scope, j job) error {
	if j.WorkerID == "" {
		return nil
	}
	rows, err := tx.QueryContext(ctx, `SELECT `+questionColumns+`,r.sequence,p.name,r.body`+questionTables+`JOIN job_question_replies r ON r.project_id=q.project_id AND r.question_id=q.id JOIN users p ON p.id=r.user_id
		WHERE q.project_id=? AND q.job_id=? AND q.state<>'withdrawn' AND r.writer='user' AND r.message_id='' ORDER BY r.sequence`, j.ProjectID, j.ID)
	if err != nil {
		return err
	}
	type pending struct {
		question     jobQuestion
		sequence     int64
		person, body string
	}
	var waiting []pending
	for rows.Next() {
		var p pending
		if p.question, err = scanQuestion(rows, &p.sequence, &p.person, &p.body); err != nil {
			rows.Close()
			return err
		}
		waiting = append(waiting, p)
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return err
	}
	for _, p := range waiting {
		delivered, err := deliverReply(ctx, tx, scope, p.question, p.sequence, p.person, p.body, j)
		if err != nil {
			return err
		}
		if delivered {
			if err := questionChanged(ctx, tx, scope, p.question); err != nil {
				return err
			}
		}
	}
	return nil
}

type askRequest struct {
	Question    string   `json:"question"`
	Detail      string   `json:"detail,omitempty"`
	Options     []string `json:"options,omitempty"`
	Recommended string   `json:"recommended,omitempty"`
	HeldStep    string   `json:"held_step,omitempty"`
	WholeJob    bool     `json:"whole_job,omitempty"`
	// Files are pictures and pages already on the job that the question is about.
	Files []string `json:"files,omitempty"`
	// ForUser names one person, or everyone. Empty is whoever asked for the job.
	ForUser string `json:"for_user,omitempty"`
}

func (r *askRequest) normalize() error {
	r.Question, r.HeldStep, r.Recommended, r.ForUser = strings.TrimSpace(r.Question), strings.TrimSpace(r.HeldStep), strings.TrimSpace(r.Recommended), strings.TrimSpace(r.ForUser)
	if !validPerson(r.ForUser) {
		return invalidPerson("for_user")
	}
	if !validCheckpointText(r.Question, maxQuestionBytes, true) || !validCheckpointText(r.Detail, maxQuestionDetailBytes, false) {
		return core.Fail("validation_failed", "Write a question of at most 1000 bytes. Put background in detail, at most 4 KiB.", http.StatusBadRequest)
	}
	if (r.HeldStep != "") == r.WholeJob || !validCheckpointText(r.HeldStep, maxQuestionStepBytes, false) {
		return core.Fail("validation_failed", "Say what waits: name the one step in held_step (at most 500 bytes), or set whole_job.", http.StatusBadRequest)
	}
	options := []string{}
	for _, option := range r.Options {
		option = strings.TrimSpace(option)
		if !validCheckpointText(option, maxQuestionOptionBytes, true) || slices.Contains(options, option) {
			return core.Fail("validation_failed", "Give up to four different options of at most 300 bytes each.", http.StatusBadRequest)
		}
		options = append(options, option)
	}
	r.Options = options
	if len(options) > maxQuestionOptions || len(options) == 1 {
		return core.Fail("validation_failed", "Give two to four options, or none for a typed answer.", http.StatusBadRequest)
	}
	if r.Recommended != "" && !slices.Contains(options, r.Recommended) {
		return core.Fail("validation_failed", "recommended must repeat one of the options.", http.StatusBadRequest)
	}
	if !validFileIDs(r.Files) {
		return core.Fail("validation_failed", "files takes up to twelve different IDs of files on this job.", http.StatusBadRequest)
	}
	return nil
}

func invalidPerson(field string) error {
	return core.Fail("validation_failed", field+" takes one person's name or ID, at most 128 bytes.", http.StatusBadRequest)
}

// questionMutation runs the shared start of every question write.
func questionMutation(store *core.Store, w http.ResponseWriter, r *http.Request, request any) (core.Scope, string, bool) {
	scope, err := apiroutes.Authorize(store, r)
	if err == nil {
		_, err = core.QueryKeys(r, "invalid_query")
	}
	if err == nil {
		err = core.ReadJSON(w, r, request)
	}
	var key string
	if err == nil {
		key, err = core.IdempotencyKey(r, "idempotency_key_required")
	}
	if err != nil {
		core.WriteError(w, err)
		return core.Scope{}, "", false
	}
	return scope, key, true
}

func requireAgent(scope core.Scope) error {
	if scope.WorkerID == "" || scope.BrowserSession() {
		return core.Fail("worker_required", "Only an agent acting as its worker can ask or settle a job question.", http.StatusBadRequest)
	}
	return nil
}

func askQuestion(store *core.Store, config registration) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var req askRequest
		scope, key, ok := questionMutation(store, w, r, &req)
		if !ok {
			return
		}
		if err := requireAgent(scope); err != nil {
			core.WriteError(w, err)
			return
		}
		if err := req.normalize(); err != nil {
			core.WriteError(w, err)
			return
		}
		jobID := r.PathValue("job_id")
		result, err := store.Mutate(r.Context(), scope, core.Mutation{Operation: "jobs.question_ask", Target: jobID, Key: key, Request: req}, func(ctx context.Context, tx *sql.Tx) (any, error) {
			return insertQuestion(ctx, tx, scope, jobID, req, config)
		})
		if err != nil {
			core.WriteError(w, err)
			return
		}
		config.pusher.nudge()
		core.WriteJSON(w, http.StatusCreated, json.RawMessage(result))
	}
}

func insertQuestion(ctx context.Context, tx *sql.Tx, scope core.Scope, jobID string, req askRequest, config registration) (any, error) {
	if err := core.CheckActiveWorker(ctx, tx, scope.ProjectID, scope.WorkerID); err != nil {
		return nil, err
	}
	j, err := readJob(ctx, tx, scope.ProjectID, jobID)
	if err != nil {
		return nil, err
	}
	if j.Status == "completed" {
		return nil, core.Fail("job_completed", "Reopen the job before asking a question on it.", http.StatusConflict)
	}
	user, err := questionAddressee(ctx, tx, scope.ProjectID, jobID, req.ForUser)
	if err != nil {
		return nil, err
	}
	var open int
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM job_questions WHERE project_id=? AND job_id=? AND state IN ('open','replied')`, scope.ProjectID, jobID).Scan(&open); err != nil {
		return nil, err
	}
	if open >= maxOpenQuestions {
		return nil, core.Fail("too_many_questions", "This job already has five unsettled questions. Settle one first.", http.StatusConflict)
	}
	options, err := json.Marshal(req.Options)
	if err != nil {
		return nil, err
	}
	q := jobQuestion{ID: core.NewID("question"), JobID: jobID, State: questionOpen, Revision: 1, projectID: scope.ProjectID}
	if req.WholeJob {
		q.BlockerID = core.NewID("blocker")
	}
	at := timestamp()
	if _, err := tx.ExecContext(ctx, `INSERT INTO job_questions(project_id,id,job_id,worker_id,actor_id,user_id,question,detail,options_json,recommended,held_step,blocker_id,state,revision,created_at,updated_at)
		VALUES(?,?,?,?,?,nullif(?,''),?,?,?,?,?,?,?,1,?,?)`, scope.ProjectID, q.ID, jobID, scope.WorkerID, scope.PrincipalID, user, req.Question, req.Detail, string(options),
		req.Recommended, req.HeldStep, q.BlockerID, q.State, at, at); err != nil {
		return nil, err
	}
	if err := attachFiles(ctx, tx, scope.ProjectID, jobID, q.ID, req.Files); err != nil {
		return nil, err
	}
	if err := queueQuestionPushes(ctx, tx, scope.ProjectID, q.ID, user); err != nil {
		return nil, err
	}
	if req.WholeJob {
		if _, err := applyJobChange(ctx, tx, scope, jobID, editRequest{ExpectedRevision: j.Revision,
			AddBlocker: &jobblocker.Input{Kind: jobblocker.Text, Text: "Waiting for the user's answer: " + req.Question},
			question:   &questionWait{blockerID: q.BlockerID}}, config, nil); err != nil {
			return nil, err
		}
	}
	if err := questionChanged(ctx, tx, scope, q); err != nil {
		return nil, err
	}
	return questionReceipt{ID: q.ID, JobID: jobID, Revision: q.Revision, State: q.State, Outcome: "asked"}, nil
}

type questionPatch struct {
	ExpectedRevision int64  `json:"expected_revision"`
	Action           string `json:"action"`
	Text             string `json:"text,omitempty"`
	ForUser          string `json:"for_user,omitempty"`
}

func questionConflict(current int64) error {
	return &core.Error{Code: "question_revision_conflict", Message: "The question has changed. Read it again first.", Status: http.StatusConflict,
		Details: map[string]int64{"current_revision": current}}
}

func updateQuestion(store *core.Store, config registration) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var req questionPatch
		scope, key, ok := questionMutation(store, w, r, &req)
		if !ok {
			return
		}
		if err := requireAgent(scope); err != nil {
			core.WriteError(w, err)
			return
		}
		req.Text, req.ForUser = strings.TrimSpace(req.Text), strings.TrimSpace(req.ForUser)
		needsText := req.Action == "follow_up" || req.Action == "withdraw"
		if req.ExpectedRevision < 1 || !slices.Contains([]string{"accept", "follow_up", "withdraw", "send_to"}, req.Action) ||
			!validCheckpointText(req.Text, maxQuestionReplyBytes, needsText) || !needsText && req.Text != "" ||
			(req.Action == "send_to") != (req.ForUser != "") || !validPerson(req.ForUser) {
			core.WriteError(w, core.Fail("validation_failed", "Use accept without text, follow_up with your next question, withdraw with a reason, or send_to with for_user, and the question's current revision.", http.StatusBadRequest))
			return
		}
		jobID, id := r.PathValue("job_id"), r.PathValue("question_id")
		result, err := store.Mutate(r.Context(), scope, core.Mutation{Operation: "jobs.question_update", Target: id, Key: key, Request: req}, func(ctx context.Context, tx *sql.Tx) (any, error) {
			if err := core.CheckActiveWorker(ctx, tx, scope.ProjectID, scope.WorkerID); err != nil {
				return nil, err
			}
			q, err := readQuestion(ctx, tx, scope.ProjectID, id)
			if err != nil {
				return nil, err
			}
			if q.JobID != jobID {
				return nil, core.Fail("not_found", "The question was not found on this job.", http.StatusNotFound)
			}
			if q.Revision != req.ExpectedRevision {
				return nil, questionConflict(q.Revision)
			}
			if q.settled() {
				return nil, questionSettled()
			}
			at := timestamp()
			switch req.Action {
			case "accept":
				if q.State != questionReplied {
					return nil, core.Fail("question_unanswered", "The user has not answered this question yet.", http.StatusConflict)
				}
				err = setQuestionState(ctx, tx, scope, &q, questionAnswered, "", at)
			case "withdraw":
				err = setQuestionState(ctx, tx, scope, &q, questionWithdrawn, req.Text, at)
			case "send_to":
				err = sendQuestionTo(ctx, tx, scope, &q, req.ForUser, at)
			default:
				// Nobody would see a follow-up to someone who has lost access.
				if q.userID != "" {
					on, err := personOnProject(ctx, tx, scope.ProjectID, q.userID)
					if err != nil {
						return nil, err
					}
					if !on {
						return nil, core.Fail("person_not_on_project", q.UserName+" can no longer change this project. Send the question to someone else first, with action send_to.", http.StatusConflict)
					}
				}
				replies, readErr := readReplies(ctx, tx, scope.ProjectID, id)
				if readErr != nil {
					return nil, readErr
				}
				asked := 0
				for _, reply := range replies {
					if reply.Writer == "worker" {
						asked++
					}
				}
				if asked >= maxFollowUps {
					return nil, core.Fail("too_many_replies", "This question has ten follow-ups. Withdraw it and ask a clearer one.", http.StatusConflict)
				}
				if _, err = addReply(ctx, tx, scope, q, "", req.Text, at); err == nil {
					err = setQuestionState(ctx, tx, scope, &q, questionOpen, "", at)
				}
			}
			if err != nil {
				return nil, err
			}
			if q.settled() {
				j, err := readJob(ctx, tx, scope.ProjectID, jobID)
				if err != nil {
					return nil, err
				}
				if err := releaseWait(ctx, tx, scope, q, config, j.WorkerID == scope.WorkerID); err != nil {
					return nil, err
				}
			}
			return questionReceipt{ID: q.ID, JobID: jobID, Revision: q.Revision, State: q.State, Outcome: "updated"}, nil
		})
		if err != nil {
			core.WriteError(w, err)
			return
		}
		config.pusher.nudge()
		core.WriteJSON(w, http.StatusOK, json.RawMessage(result))
	}
}

// sendQuestionTo gives an unsettled question to someone else, or to everyone. It
// is new for them, so it needs an answer again and notifies them.
func sendQuestionTo(ctx context.Context, tx *sql.Tx, scope core.Scope, q *jobQuestion, wanted, at string) error {
	user := ""
	if !strings.EqualFold(wanted, core.Everyone) {
		person, err := findPerson(ctx, tx, scope.ProjectID, wanted)
		if err != nil {
			return err
		}
		user = person.ID
	}
	if _, err := tx.ExecContext(ctx, `UPDATE job_questions SET user_id=nullif(?,''),taken_by=NULL,away=0 WHERE project_id=? AND id=?`, user, q.projectID, q.ID); err != nil {
		return err
	}
	if err := queueQuestionPushes(ctx, tx, q.projectID, q.ID, user); err != nil {
		return err
	}
	return setQuestionState(ctx, tx, scope, q, questionOpen, "", at)
}

func questionSettled() error {
	return core.Fail("question_settled", "This question is already settled.", http.StatusConflict)
}
