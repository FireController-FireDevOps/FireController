package inbox

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/FireController-FireDevOps/FireController/internal/apiroutes"
	"github.com/FireController-FireDevOps/FireController/internal/core"
)

// A page question is a message a person sends from a PR, job or worker page. It
// goes to whoever has the job, to that worker, or from a PR to the project
// coordinator, as an ordinary question message. The replies are read back on that page and in the person's
// inbox. See docs/page-questions.md.
const (
	pagePull   = "pull"
	pageJob    = "job"
	pageWorker = "worker"
	// The rest of the 16 KiB message body holds the page address and how to reply.
	maxPageQuestionBytes  = 8 << 10
	pageConversationLimit = 10
	pageReplyLimit        = 20
	// pageUnreadLimit is how many new replies one conversation shows at once. Older
	// ones follow when these are read.
	pageUnreadLimit   = 100
	pageQuestionEvent = "page_question.changed"
	pageMailboxName   = "Page questions"
)

// pageMailbox is the project's sender for page questions. Its worker row is
// created already retired, so it is in no roster, wake or assignment; only a
// reply inside a page question's conversation may be sent to it.
func pageMailbox(project string) string {
	digest := sha256.Sum256([]byte("page-questions:" + project))
	return "worker_" + hex.EncodeToString(digest[:16])
}

func isPageQuestionConversation(ctx context.Context, tx *sql.Tx, project, conversation string) (bool, error) {
	var found bool
	err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM page_questions WHERE project_id=? AND conversation_id=?)`, project, conversation).Scan(&found)
	return found, err
}

func pageQuestionChanged(ctx context.Context, tx *sql.Tx, scope core.Scope, conversation string) error {
	return core.AppendEvent(ctx, tx, scope, pageQuestionEvent, conversation, 1, struct{}{})
}

type pageQuestionRequest struct {
	Page           string `json:"page"`
	PageID         string `json:"page_id"`
	Question       string `json:"question"`
	ConversationID string `json:"conversation_id,omitempty"`
	// ReadReplyIDs are the new replies the person was shown when they wrote back.
	ReadReplyIDs []string `json:"read_reply_ids,omitempty"`
	// ProjectID is set when a person writes back from another project's inbox.
	ProjectID string `json:"project_id,omitempty"`
}

func validPage(page, id string) bool {
	if page == pagePull {
		number, err := strconv.ParseInt(id, 10, 32)
		return err == nil && number > 0 && strconv.FormatInt(number, 10) == id
	}
	return (page == pageJob || page == pageWorker) && cleanID(id) && utf8.ValidString(id)
}

// pageAddress describes the page and links to it. The link is absolute only
// when the request carries a verified same-origin browser address.
func pageAddress(r *http.Request, project, page, id string) (string, string) {
	name, path := "PR #"+id, "/reviews/pulls/"+id
	switch page {
	case pageJob:
		name, path = "job "+id, "/jobs/"+url.PathEscape(id)
	case pageWorker:
		name, path = "your page", "/workers/"+url.PathEscape(id)
	}
	link := "/projects/" + url.PathEscape(project) + path
	if core.BrowserSessionOrigin(r, true) == nil {
		link = r.Header.Get("Origin") + link
	}
	return name, link
}

func checkPage(ctx context.Context, tx *sql.Tx, project, page, id string) error {
	query := `SELECT EXISTS(SELECT 1 FROM jobs WHERE project_id=? AND id=?)`
	switch page {
	case pagePull:
		query = `SELECT EXISTS(SELECT 1 FROM review_pull_versions WHERE project_id=? AND number=CAST(? AS INTEGER))`
	case pageWorker:
		query = `SELECT EXISTS(SELECT 1 FROM workers WHERE project_id=? AND id=?)`
		if id == pageMailbox(project) {
			return missing(sql.ErrNoRows)
		}
	}
	var found bool
	if err := tx.QueryRowContext(ctx, query, project, id).Scan(&found); err != nil {
		return err
	}
	if !found {
		return missing(sql.ErrNoRows)
	}
	return nil
}

func (h *handler) askPageQuestion(w http.ResponseWriter, r *http.Request) {
	scope, err := apiroutes.Authorize(h.store, r)
	if err != nil {
		core.WriteError(w, err)
		return
	}
	if _, err = core.QueryKeys(r, "validation_failed"); err != nil {
		core.WriteError(w, err)
		return
	}
	var request pageQuestionRequest
	if err = core.ReadJSON(w, r, &request); err != nil {
		core.WriteError(w, err)
		return
	}
	if !validPage(request.Page, request.PageID) || strings.TrimSpace(request.Question) == "" || len(request.Question) > maxPageQuestionBytes || !utf8.ValidString(request.Question) || request.ConversationID != "" && !cleanID(request.ConversationID) || len(request.ReadReplyIDs) > 0 && request.ConversationID == "" || !validReplies(request.ReadReplyIDs) {
		core.WriteError(w, core.Fail("validation_failed", "Provide a pull, job or worker page and a nonempty question of at most 8 KiB.", http.StatusBadRequest))
		return
	}
	key, err := mutationKey(r)
	if err != nil {
		core.WriteError(w, err)
		return
	}
	if request.ProjectID != "" && request.ProjectID != scope.ProjectID {
		if !scope.BrowserSession() {
			core.WriteError(w, core.Fail("browser_session_required", "Only a person signed in to the website can write to another project.", http.StatusForbidden))
			return
		}
		if scope, err = h.store.BrowserProjectWriteScope(r, request.ProjectID); err != nil {
			core.WriteError(w, err)
			return
		}
	}
	name, link := pageAddress(r, scope.ProjectID, request.Page, request.PageID)
	mailbox := pageMailbox(scope.ProjectID)
	result, err := h.store.Mutate(r.Context(), scope, core.Mutation{Operation: "page_questions.ask", Target: "collection", Key: key, Request: request}, func(ctx context.Context, tx *sql.Tx) (any, error) {
		if err := checkPage(ctx, tx, scope.ProjectID, request.Page, request.PageID); err != nil {
			return nil, err
		}
		to, err := readPageRecipient(ctx, tx, scope.ProjectID, request.Page, request.PageID)
		if err != nil {
			return nil, err
		}
		recipient := to.WorkerID
		switch to.Kind {
		case toNobody:
			if request.Page == pageWorker {
				return nil, core.Fail("worker_retired", "This worker is retired, so nobody would read the message.", http.StatusConflict)
			}
			if recipient, _, err = resolveRecipient(ctx, tx, scope.ProjectID, CoordinatorRecipient); err != nil {
				return nil, err
			}
		case toNextHolder:
			recipient = mailbox
		}
		var person pagePerson
		if scope.BrowserSession() {
			if person.id, person.name, err = core.EnsureLoginUser(ctx, tx, scope.PrincipalID); err != nil {
				return nil, err
			}
		}
		at := time.Now().UTC().Format(time.RFC3339Nano)
		if err := ensurePageMailbox(ctx, tx, scope, mailbox, at); err != nil {
			return nil, err
		}
		id, conversation := core.NewID("msg"), request.ConversationID
		var reply any
		if conversation == "" {
			conversation = core.NewID("conv")
			if _, err := tx.ExecContext(ctx, `INSERT INTO inbox_conversations(project_id,id,root_message_id) VALUES(?,?,?)`, scope.ProjectID, conversation, id); err != nil {
				return nil, err
			}
			if person.id != "" {
				if _, err := tx.ExecContext(ctx, `INSERT INTO page_question_people(project_id,conversation_id,user_id) VALUES(?,?,?)`, scope.ProjectID, conversation, person.id); err != nil {
					return nil, err
				}
			}
		} else {
			var last string
			if err := tx.QueryRowContext(ctx, `SELECT m.id FROM inbox_messages m WHERE m.project_id=?1 AND m.conversation_id=?2
 AND EXISTS(SELECT 1 FROM page_questions q WHERE q.project_id=?1 AND q.conversation_id=?2 AND q.page=?3 AND q.page_id=?4)
 ORDER BY m.sequence DESC LIMIT 1`, scope.ProjectID, conversation, request.Page, request.PageID).Scan(&last); err != nil {
				return nil, missing(err)
			}
			owner, err := conversationPerson(ctx, tx, scope.ProjectID, conversation)
			if err != nil {
				return nil, err
			}
			if owner.id != person.id {
				return nil, core.Fail("not_your_conversation", "This conversation is someone else's. Send a new message instead.", http.StatusForbidden)
			}
			if len(request.ReadReplyIDs) > 0 {
				if err := readReplies(ctx, tx, scope.ProjectID, conversation, request.ReadReplyIDs); err != nil {
					return nil, err
				}
			}
			reply = last
		}
		from, shows := "Message", "The reply shows on that page."
		if person.name != "" {
			from, shows = "Message from "+person.name, "The reply shows on that page and in their inbox."
		}
		if request.Page != pageWorker {
			from += " on " + name
		}
		body := fmt.Sprintf("%s: %s\n\nPage: %s\nReply to this message, addressed to its sender (%s). %s", from, request.Question, link, mailbox, shows)
		if _, err := tx.ExecContext(ctx, `INSERT INTO inbox_messages(project_id,id,conversation_id,sender_worker_id,recipient_worker_id,reply_to_message_id,body,created_at,kind,question_state) VALUES(?,?,?,?,?,?,?,?,?,?)`,
			scope.ProjectID, id, conversation, mailbox, recipient, reply, body, at, questionKind, questionOpen); err != nil {
			return nil, err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO inbox_recipient_state(project_id,message_id,worker_id) VALUES(?,?,?)`, scope.ProjectID, id, recipient); err != nil {
			return nil, err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO page_questions(project_id,message_id,conversation_id,page,page_id,question) VALUES(?,?,?,?,?,?)`,
			scope.ProjectID, id, conversation, request.Page, request.PageID, request.Question); err != nil {
			return nil, err
		}
		if err := core.AppendEvent(ctx, tx, scope, "message.sent", id, 1, map[string]string{"conversation_id": conversation, "sender_worker_id": mailbox, "recipient_worker_id": recipient}); err != nil {
			return nil, err
		}
		if err := pageQuestionChanged(ctx, tx, scope, conversation); err != nil {
			return nil, err
		}
		notice, err := core.NoticeForQuestion(ctx, tx, scope, to.WorkerID, request.Page == pageWorker, to.Kind == toHolder)
		if err != nil {
			return nil, err
		}
		return receipt{ID: id, ConversationID: conversation, Outcome: "sent", WorkerNotice: notice}, nil
	})
	if err != nil {
		core.WriteError(w, err)
		return
	}
	core.WriteNoticeReceipt(w, r, http.StatusCreated, result)
}

func ensurePageMailbox(ctx context.Context, tx *sql.Tx, scope core.Scope, mailbox, at string) error {
	inserted, err := tx.ExecContext(ctx, `INSERT INTO workers(project_id,id,name) VALUES(?,?,?) ON CONFLICT(project_id,id) DO NOTHING`, scope.ProjectID, mailbox, pageMailboxName)
	if err != nil {
		return err
	}
	if n, err := inserted.RowsAffected(); err != nil || n == 0 {
		return err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO worker_retirements(project_id,worker_id,retired_at,actor_id) VALUES(?,?,?,?)`, scope.ProjectID, mailbox, at, scope.PrincipalID)
	return err
}

type pageReply struct {
	ID         string `json:"id"`
	WorkerID   string `json:"worker_id"`
	WorkerName string `json:"worker_name"`
	Body       string `json:"body"`
	CreatedAt  string `json:"created_at"`
	// Unread is only ever true for the conversation's own person.
	Unread bool `json:"unread,omitempty"`
	// Late is true when the agent no longer had the job.
	Late     bool `json:"late,omitempty"`
	sequence int64
	question string
}

type pageQuestion struct {
	ID          string `json:"id"`
	Question    string `json:"question"`
	State       string `json:"state"`
	CloseReason string `json:"close_reason,omitempty"`
	CreatedAt   string `json:"created_at"`
	// Waiting is true while nobody has the job, so nobody has the message yet.
	Waiting  bool        `json:"waiting,omitempty"`
	Replies  []pageReply `json:"replies"`
	sequence int64
}

type pageConversation struct {
	ConversationID string `json:"conversation_id"`
	// UserName is whose conversation it is. Older ones belong to nobody.
	UserName  string         `json:"user_name,omitempty"`
	Mine      bool           `json:"mine,omitempty"`
	Questions []pageQuestion `json:"questions"`
}

type pageQuestions struct {
	ProjectID string `json:"project_id"`
	// To is who a new message from this page goes to now.
	To pageRecipient `json:"to"`
	// The newest conversations on this page, newest first.
	Items []pageConversation `json:"items"`
	// Older conversations or replies are left out.
	Truncated bool `json:"truncated"`
}

func (h *handler) readPageQuestions(w http.ResponseWriter, r *http.Request) {
	scope, err := apiroutes.Authorize(h.store, r)
	if err != nil {
		core.WriteError(w, err)
		return
	}
	if _, err = core.QueryKeys(r, "validation_failed", "page", "page_id"); err != nil {
		core.WriteError(w, err)
		return
	}
	page, id := r.URL.Query().Get("page"), r.URL.Query().Get("page_id")
	if !validPage(page, id) {
		core.WriteError(w, core.Fail("validation_failed", "Select a pull, job or worker page.", http.StatusBadRequest))
		return
	}
	result := pageQuestions{ProjectID: scope.ProjectID, Items: []pageConversation{}}
	err = h.store.Read(r.Context(), scope, func(ctx context.Context, tx *sql.Tx) error {
		viewer, err := sessionPerson(ctx, tx, scope)
		if err != nil {
			return err
		}
		if result.To, err = pageGoesTo(ctx, tx, scope.ProjectID, page, id); err != nil {
			return err
		}
		rows, err := tx.QueryContext(ctx, `SELECT q.conversation_id FROM page_questions q JOIN inbox_messages m ON m.project_id=q.project_id AND m.id=q.message_id
 WHERE q.project_id=? AND q.page=? AND q.page_id=? GROUP BY q.conversation_id ORDER BY max(m.sequence) DESC LIMIT ?`, scope.ProjectID, page, id, pageConversationLimit+1)
		if err != nil {
			return err
		}
		conversations, err := selectedIDs(rows)
		if err != nil {
			return err
		}
		if len(conversations) > pageConversationLimit {
			conversations, result.Truncated = conversations[:pageConversationLimit], true
		}
		for _, conversation := range conversations {
			item, truncated, err := readPageConversation(ctx, tx, scope.ProjectID, conversation, viewer.id)
			if err != nil {
				return err
			}
			result.Truncated = result.Truncated || truncated
			result.Items = append(result.Items, item)
		}
		return nil
	})
	if err != nil {
		core.WriteError(w, err)
		return
	}
	core.WriteJSON(w, http.StatusOK, result)
}

// readPageConversation returns the newest questions and replies of one
// conversation, oldest first, with every reply its person has not read and the
// message each reply answers, however old. Messages agents send each other in the
// same conversation are not addressed to the page and stay out.
func readPageConversation(ctx context.Context, tx *sql.Tx, project, conversation, viewer string) (pageConversation, bool, error) {
	mailbox := pageMailbox(project)
	item := pageConversation{ConversationID: conversation, Questions: []pageQuestion{}}
	owner, err := conversationPerson(ctx, tx, project, conversation)
	if err != nil {
		return item, false, err
	}
	item.UserName, item.Mine = owner.name, viewer != "" && owner.id == viewer
	const fromAgents = `m.project_id=?1 AND m.conversation_id=?2 AND m.recipient_worker_id=?3 AND m.sender_worker_id<>?3 AND m.origin_kind='worker'`
	rows, err := tx.QueryContext(ctx, `SELECT m.sequence,m.id,m.sender_worker_id,coalesce(w.name,m.sender_worker_id),m.body,m.created_at,coalesce(p.question_id,''),coalesce(p.read=0,0),coalesce(p.late,0) FROM inbox_messages m
 LEFT JOIN page_replies p ON p.project_id=m.project_id AND p.message_id=m.id
 LEFT JOIN workers w ON w.project_id=m.project_id AND w.id=m.sender_worker_id
 WHERE `+fromAgents+` AND (m.id IN (SELECT m.id FROM inbox_messages m WHERE `+fromAgents+` ORDER BY m.sequence DESC LIMIT ?4)
  OR ?5 AND m.id IN (SELECT m.id FROM inbox_messages m JOIN page_replies n ON n.project_id=m.project_id AND n.message_id=m.id AND n.read=0 WHERE `+fromAgents+` ORDER BY m.sequence DESC LIMIT ?6))
 ORDER BY m.sequence`, project, conversation, mailbox, pageReplyLimit, item.Mine, pageUnreadLimit)
	if err != nil {
		return item, false, err
	}
	var replies []pageReply
	answered := []string{}
	for rows.Next() {
		var reply pageReply
		if err := rows.Scan(&reply.sequence, &reply.ID, &reply.WorkerID, &reply.WorkerName, &reply.Body, &reply.CreatedAt, &reply.question, &reply.Unread, &reply.Late); err != nil {
			rows.Close()
			return item, false, err
		}
		reply.Unread = reply.Unread && item.Mine
		replies, answered = append(replies, reply), append(answered, reply.question)
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return item, false, err
	}
	parents, err := json.Marshal(answered)
	if err != nil {
		return item, false, err
	}
	rows, err = tx.QueryContext(ctx, `SELECT m.sequence,m.id,q.question,m.question_state,m.close_reason,m.created_at,m.question_state='open' AND m.recipient_worker_id=?3 FROM page_questions q
 JOIN inbox_messages m ON m.project_id=q.project_id AND m.id=q.message_id
 WHERE q.project_id=?1 AND q.conversation_id=?2 AND (m.id IN (SELECT value FROM json_each(?5)) OR m.id IN (SELECT m.id FROM page_questions q
  JOIN inbox_messages m ON m.project_id=q.project_id AND m.id=q.message_id WHERE q.project_id=?1 AND q.conversation_id=?2 ORDER BY m.sequence DESC LIMIT ?4))
 ORDER BY m.sequence`, project, conversation, mailbox, pageReplyLimit, string(parents))
	if err != nil {
		return item, false, err
	}
	for rows.Next() {
		value := pageQuestion{Replies: []pageReply{}}
		if err := rows.Scan(&value.sequence, &value.ID, &value.Question, &value.State, &value.CloseReason, &value.CreatedAt, &value.Waiting); err != nil {
			rows.Close()
			return item, false, err
		}
		item.Questions = append(item.Questions, value)
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return item, false, err
	}
	for _, reply := range replies {
		for i := len(item.Questions) - 1; i >= 0; i-- {
			// Replies from before each one named its message follow the one before them.
			if item.Questions[i].ID == reply.question || reply.question == "" && item.Questions[i].sequence < reply.sequence {
				item.Questions[i].Replies = append(item.Questions[i].Replies, reply)
				break
			}
		}
	}
	var all int
	err = tx.QueryRowContext(ctx, `SELECT (SELECT count(*) FROM inbox_messages m WHERE `+fromAgents+`)+(SELECT count(*) FROM page_questions WHERE project_id=?1 AND conversation_id=?2)`, project, conversation, mailbox).Scan(&all)
	return item, all > len(replies)+len(item.Questions), err
}
