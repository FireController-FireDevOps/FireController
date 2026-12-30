package inbox

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/apiroutes"
	"github.com/FireController-FireDevOps/FireController/internal/core"
)

// The people side of page messages: who a message goes to, whose conversation
// it is, and the replies they have not read yet. See docs/page-questions.md.

// personRepliesLimit is how many conversations with a new reply an inbox lists.
const personRepliesLimit = 100

const (
	toHolder      = "holder"
	toCoordinator = "coordinator"
	toNextHolder  = "next_holder"
	toNobody      = "nobody"
)

// pageRecipient is who a message sent from a page now goes to.
type pageRecipient struct {
	Kind       string `json:"kind"`
	WorkerName string `json:"worker_name,omitempty"`
	WorkerID   string `json:"worker_id,omitempty"`
}

// readPageRecipient picks who has the job. A job nobody has keeps the message
// for whoever takes it next. A PR page, and a finished job whose agent is gone,
// use the coordinator. A worker's own page is for that worker only.
func readPageRecipient(ctx context.Context, tx *sql.Tx, project, page, id string) (pageRecipient, error) {
	if page == pageWorker {
		to := pageRecipient{Kind: toHolder}
		err := tx.QueryRowContext(ctx, `SELECT w.id,w.name FROM workers w WHERE w.project_id=? AND w.id=?
 AND NOT EXISTS(SELECT 1 FROM worker_retirements r WHERE r.project_id=w.project_id AND r.worker_id=w.id)`, project, id).Scan(&to.WorkerID, &to.WorkerName)
		if errors.Is(err, sql.ErrNoRows) {
			return pageRecipient{Kind: toNobody}, nil
		}
		return to, err
	}
	if page == pageJob {
		to := pageRecipient{Kind: toHolder}
		var status string
		if err := tx.QueryRowContext(ctx, `SELECT j.status,coalesce(w.id,''),coalesce(w.name,'') FROM jobs j
 LEFT JOIN workers w ON w.project_id=j.project_id AND w.id=j.worker_id AND NOT EXISTS(SELECT 1 FROM worker_retirements r WHERE r.project_id=w.project_id AND r.worker_id=w.id)
 WHERE j.project_id=? AND j.id=?`, project, id).Scan(&status, &to.WorkerID, &to.WorkerName); err != nil {
			return to, missing(err)
		}
		if to.WorkerID != "" {
			return to, nil
		}
		if status != "completed" {
			return pageRecipient{Kind: toNextHolder}, nil
		}
	}
	coordinator, err := RoleHolder(ctx, tx, project, RoleCoordinator)
	if err != nil || coordinator == "" {
		return pageRecipient{Kind: toNobody}, err
	}
	to := pageRecipient{Kind: toCoordinator, WorkerID: coordinator}
	err = tx.QueryRowContext(ctx, `SELECT name FROM workers WHERE project_id=? AND id=?`, project, coordinator).Scan(&to.WorkerName)
	return to, err
}

// pageGoesTo is readPageRecipient for showing. Nothing can be sent from a page
// that is gone.
func pageGoesTo(ctx context.Context, tx *sql.Tx, project, page, id string) (pageRecipient, error) {
	to, err := readPageRecipient(ctx, tx, project, page, id)
	var refused *core.Error
	if errors.As(err, &refused) && refused.Code == "not_found" {
		return pageRecipient{Kind: toNobody}, nil
	}
	return to, err
}

type pagePerson struct{ id, name string }

// sessionPerson is the person signed in, or nobody for an agent's login.
func sessionPerson(ctx context.Context, tx *sql.Tx, scope core.Scope) (pagePerson, error) {
	var person pagePerson
	if !scope.BrowserSession() {
		return person, nil
	}
	err := tx.QueryRowContext(ctx, `SELECT u.id,u.name FROM user_logins l JOIN users u ON u.id=l.user_id WHERE l.principal_id=?`, scope.PrincipalID).Scan(&person.id, &person.name)
	if errors.Is(err, sql.ErrNoRows) {
		err = nil
	}
	return person, err
}

// conversationPerson is whose conversation it is. Conversations from before
// people had inboxes belong to nobody.
func conversationPerson(ctx context.Context, tx *sql.Tx, project, conversation string) (pagePerson, error) {
	var person pagePerson
	err := tx.QueryRowContext(ctx, `SELECT u.id,u.name FROM page_question_people p JOIN users u ON u.id=p.user_id WHERE p.project_id=? AND p.conversation_id=?`, project, conversation).Scan(&person.id, &person.name)
	if errors.Is(err, sql.ErrNoRows) {
		err = nil
	}
	return person, err
}

// MoveJobMessages hands a job's unanswered page messages to whoever has it now,
// which takes them out of the last holder's inbox. Call it in the transaction
// that changed the job's holder or status. It refuses a change that would leave
// a waiting message with nobody.
func MoveJobMessages(ctx context.Context, tx *sql.Tx, scope core.Scope, job string) error {
	rows, err := tx.QueryContext(ctx, `SELECT m.id,m.conversation_id,m.sender_worker_id,m.origin_kind,r.seen,r.revision,m.recipient_worker_id FROM page_questions q
 JOIN inbox_messages m ON m.project_id=q.project_id AND m.id=q.message_id
 JOIN inbox_recipient_state r ON r.project_id=m.project_id AND r.message_id=m.id AND r.worker_id=m.recipient_worker_id
 WHERE q.project_id=? AND q.page='job' AND q.page_id=? AND m.question_state='open' ORDER BY m.sequence`, scope.ProjectID, job)
	if err != nil {
		return err
	}
	type held struct {
		pendingDelivery
		holder string
	}
	var open []held
	for rows.Next() {
		var item held
		if err = rows.Scan(&item.id, &item.conversation, &item.sender, &item.origin, &item.seen, &item.revision, &item.holder); err != nil {
			break
		}
		open = append(open, item)
	}
	if err = errors.Join(err, rows.Err(), rows.Close()); err != nil || len(open) == 0 {
		return err
	}
	to, err := readPageRecipient(ctx, tx, scope.ProjectID, pageJob, job)
	if err != nil {
		return err
	}
	recipient, mailbox := to.WorkerID, pageMailbox(scope.ProjectID)
	if recipient == "" {
		recipient = mailbox
	}
	for _, item := range open {
		if to.Kind == toNobody {
			if item.holder == mailbox {
				return core.Fail("messages_waiting", "A person's message on this job has not been answered, and nobody would get it once the job is finished. Give the job to an agent, or set the project's coordinator role, first.", http.StatusConflict)
			}
			// Whoever had the job last still has the message.
			continue
		}
		if item.holder == recipient {
			continue
		}
		if err := item.forward(ctx, tx, scope, item.holder, recipient); err != nil {
			return err
		}
		if err := pageQuestionChanged(ctx, tx, scope, item.conversation); err != nil {
			return err
		}
	}
	return nil
}

// recordPageReply ties a reply to the exact message it answers and settles that
// message, unless it has moved to another agent since.
func recordPageReply(ctx context.Context, tx *sql.Tx, scope core.Scope, reply, answers string) error {
	var question, recipient, state string
	if err := tx.QueryRowContext(ctx, `WITH RECURSIVE up(id) AS (SELECT ?2 UNION SELECT m.reply_to_message_id FROM up JOIN inbox_messages m ON m.project_id=?1 AND m.id=up.id
  WHERE m.reply_to_message_id IS NOT NULL AND NOT EXISTS(SELECT 1 FROM page_questions q WHERE q.project_id=?1 AND q.message_id=up.id))
 SELECT m.id,m.recipient_worker_id,m.question_state FROM up JOIN page_questions q ON q.project_id=?1 AND q.message_id=up.id JOIN inbox_messages m ON m.project_id=?1 AND m.id=up.id LIMIT 1`,
		scope.ProjectID, answers).Scan(&question, &recipient, &state); err != nil {
		return missing(err)
	}
	// The message moved on from this agent before it replied.
	if _, err := tx.ExecContext(ctx, `INSERT INTO page_replies(project_id,message_id,question_id,late) SELECT ?1,?2,?3,?4<>?5 AND EXISTS(SELECT 1 FROM events
 WHERE project_id=?1 AND resource_id=?3 AND `+core.InboxForwardingEvent+` AND json_extract(payload_json,'$.forwarded_from_worker_id')=?4)`, scope.ProjectID, reply, question, scope.WorkerID, recipient); err != nil {
		return err
	}
	if err := queueReplyPushes(ctx, tx, scope.ProjectID, question); err != nil {
		return err
	}
	if state != questionOpen || recipient != scope.WorkerID {
		return nil
	}
	delivery, err := loadRecipientReceipt(ctx, tx, scope, question)
	if err != nil {
		return err
	}
	return delivery.resolveQuestion(ctx, tx, scope, question, answered, "")
}

// replyGather is how long a reply waits for others in the same conversation, in
// seconds, so that several close together make one notification.
const replyGather = 30

// queueReplyPushes saves a notification for each device of the person whose
// conversation this is. Later replies join one that hasn't left yet, without
// making it wait longer. created_at always changes, so the result of a send that
// is under way can't settle it. The jobs package sends them with the question
// notifications and checks access again first.
func queueReplyPushes(ctx context.Context, tx *sql.Tx, project, question string) error {
	now := time.Now().Unix()
	_, err := tx.ExecContext(ctx, `INSERT INTO reply_pushes(project_id,conversation_id,device_id,due_at,created_at)
 SELECT o.project_id,o.conversation_id,d.id,?3+?4,?3 FROM page_questions q JOIN page_question_people o ON o.project_id=q.project_id AND o.conversation_id=q.conversation_id
 JOIN user_devices d ON d.user_id=o.user_id
 WHERE q.project_id=?1 AND q.message_id=?2 AND `+core.WritableByLoginSQL("d.principal_id", "?1")+`
 ON CONFLICT(project_id,conversation_id,device_id) DO UPDATE SET attempts=0,due_at=CASE WHEN due_at>?3 THEN due_at ELSE excluded.due_at END,created_at=max(excluded.created_at,created_at+1)`,
		project, question, now, replyGather)
	return err
}

// readReplies marks exactly the replies its person was shown as read. Any other
// one in the conversation stays new.
func readReplies(ctx context.Context, tx *sql.Tx, project, conversation string, shown []string) error {
	ids, err := json.Marshal(shown)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `UPDATE page_replies SET read=1 WHERE project_id=?1 AND read=0 AND message_id IN (
 SELECT id FROM inbox_messages WHERE project_id=?1 AND conversation_id=?2 AND id IN (SELECT value FROM json_each(?3)))`, project, conversation, string(ids))
	return err
}

// validReplies bounds a list of replies someone was shown.
func validReplies(shown []string) bool {
	if len(shown) > pageUnreadLimit {
		return false
	}
	for _, id := range shown {
		if !cleanID(id) {
			return false
		}
	}
	return true
}

// PersonReply is a conversation with a reply its person has not read.
type PersonReply struct {
	ProjectID      string `json:"project_id"`
	ProjectHandle  string `json:"project_handle"`
	ProjectName    string `json:"project_name"`
	Page           string `json:"page"`
	PageID         string `json:"page_id"`
	JobTitle       string `json:"job_title,omitempty"`
	ConversationID string `json:"conversation_id"`
	// To is who a reply from here goes to now.
	To pageRecipient `json:"to"`
	// Questions holds only the messages with a new reply.
	Questions []pageQuestion `json:"questions"`
}

// PersonReplies lists a person's conversations with a new reply in these
// projects, newest first. It reports whether more are left out.
func PersonReplies(ctx context.Context, tx *sql.Tx, user string, projects []string) ([]PersonReply, bool, error) {
	allowed, err := json.Marshal(projects)
	if err != nil {
		return nil, false, err
	}
	rows, err := tx.QueryContext(ctx, `SELECT q.project_id,coalesce(h.handle,p.id),p.name,q.page,q.page_id,coalesce(j.title,''),q.conversation_id
 FROM page_replies r JOIN page_questions q ON q.project_id=r.project_id AND q.message_id=r.question_id
 JOIN page_question_people o ON o.project_id=q.project_id AND o.conversation_id=q.conversation_id
 JOIN inbox_messages m ON m.project_id=r.project_id AND m.id=r.message_id
 JOIN projects p ON p.id=q.project_id LEFT JOIN project_handles h ON h.project_id=p.id
 LEFT JOIN jobs j ON q.page='job' AND j.project_id=q.project_id AND j.id=q.page_id
 WHERE r.read=0 AND r.project_id IN (SELECT value FROM json_each(?)) AND o.user_id=?
 GROUP BY q.project_id,q.conversation_id ORDER BY max(m.sequence) DESC LIMIT ?`, string(allowed), user, personRepliesLimit+1)
	if err != nil {
		return nil, false, err
	}
	out := []PersonReply{}
	for rows.Next() {
		var item PersonReply
		if err = rows.Scan(&item.ProjectID, &item.ProjectHandle, &item.ProjectName, &item.Page, &item.PageID, &item.JobTitle, &item.ConversationID); err != nil {
			break
		}
		out = append(out, item)
	}
	if err = errors.Join(err, rows.Err(), rows.Close()); err != nil {
		return nil, false, err
	}
	more := len(out) > personRepliesLimit
	if more {
		out = out[:personRepliesLimit]
	}
	for i := range out {
		conversation, _, err := readPageConversation(ctx, tx, out[i].ProjectID, out[i].ConversationID, user)
		if err != nil {
			return nil, false, err
		}
		if out[i].To, err = pageGoesTo(ctx, tx, out[i].ProjectID, out[i].Page, out[i].PageID); err != nil {
			return nil, false, err
		}
		out[i].Questions = []pageQuestion{}
		for _, question := range conversation.Questions {
			for _, reply := range question.Replies {
				if reply.Unread {
					out[i].Questions = append(out[i].Questions, question)
					break
				}
			}
		}
	}
	return out, more, nil
}

type readRepliesRequest struct {
	// ProjectID is the conversation's project, which can differ from the one
	// open in the browser.
	ProjectID      string `json:"project_id"`
	ConversationID string `json:"conversation_id"`
	// ReplyIDs are the new replies the person was shown.
	ReplyIDs []string `json:"reply_ids"`
}

func (h *handler) markRepliesRead(w http.ResponseWriter, r *http.Request) {
	scope, err := apiroutes.Authorize(h.store, r)
	if err == nil && !scope.BrowserSession() {
		err = core.Fail("browser_session_required", "Only a person signed in to the website can use this.", http.StatusForbidden)
	}
	if err == nil {
		_, err = core.QueryKeys(r, "validation_failed")
	}
	var request readRepliesRequest
	if err == nil {
		err = core.ReadJSON(w, r, &request)
	}
	if err == nil && (request.ProjectID == "" || !cleanID(request.ConversationID) || len(request.ReplyIDs) == 0 || !validReplies(request.ReplyIDs)) {
		err = core.Fail("validation_failed", "Name the project, the conversation and the replies you have seen.", http.StatusBadRequest)
	}
	var key string
	if err == nil {
		key, err = mutationKey(r)
	}
	if err == nil {
		scope, err = h.store.BrowserProjectWriteScope(r, request.ProjectID)
	}
	if err != nil {
		core.WriteError(w, err)
		return
	}
	result, err := h.store.Mutate(r.Context(), scope, core.Mutation{Operation: "page_questions.read", Target: request.ConversationID, Key: key, Request: request}, func(ctx context.Context, tx *sql.Tx) (any, error) {
		person, err := sessionPerson(ctx, tx, scope)
		if err != nil {
			return nil, err
		}
		owner, err := conversationPerson(ctx, tx, scope.ProjectID, request.ConversationID)
		if err != nil {
			return nil, err
		}
		if person.id == "" || owner.id != person.id {
			return nil, missing(sql.ErrNoRows)
		}
		if err := readReplies(ctx, tx, scope.ProjectID, request.ConversationID, request.ReplyIDs); err != nil {
			return nil, err
		}
		return receipt{ID: request.ConversationID, ConversationID: request.ConversationID, Outcome: "read"}, pageQuestionChanged(ctx, tx, scope, request.ConversationID)
	})
	if err != nil {
		core.WriteError(w, err)
		return
	}
	core.WriteJSON(w, http.StatusOK, json.RawMessage(result))
}
