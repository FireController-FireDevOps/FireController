package inbox

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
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

// A page question is a question a person asks from a PR or job page. It goes
// to the project coordinator as an ordinary question message, and the replies are
// read back on that page. See docs/page-questions.md.
const (
	pagePull = "pull"
	pageJob  = "job"
	// The rest of the 16 KiB message body holds the page address and how to reply.
	maxPageQuestionBytes  = 8 << 10
	pageConversationLimit = 10
	pageReplyLimit        = 20
	pageQuestionEvent     = "page_question.changed"
	pageMailboxName       = "Page questions"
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
}

func validPage(page, id string) bool {
	if page == pagePull {
		number, err := strconv.ParseInt(id, 10, 32)
		return err == nil && number > 0 && strconv.FormatInt(number, 10) == id
	}
	return page == pageJob && cleanID(id) && utf8.ValidString(id)
}

// pageAddress describes the page and links to it. The link is absolute only
// when the request carries a verified same-origin browser address.
func pageAddress(r *http.Request, project, page, id string) (string, string) {
	name, path := "PR #"+id, "/reviews/pulls/"+id
	if page == pageJob {
		name, path = "job "+id, "/jobs/"+url.PathEscape(id)
	}
	link := "/projects/" + url.PathEscape(project) + path
	if core.BrowserSessionOrigin(r, true) == nil {
		link = r.Header.Get("Origin") + link
	}
	return name, link
}

func checkPage(ctx context.Context, tx *sql.Tx, project, page, id string) error {
	query := `SELECT EXISTS(SELECT 1 FROM jobs WHERE project_id=? AND id=?)`
	if page == pagePull {
		query = `SELECT EXISTS(SELECT 1 FROM review_pull_versions WHERE project_id=? AND number=CAST(? AS INTEGER))`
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
	if !validPage(request.Page, request.PageID) || strings.TrimSpace(request.Question) == "" || len(request.Question) > maxPageQuestionBytes || !utf8.ValidString(request.Question) || request.ConversationID != "" && !cleanID(request.ConversationID) {
		core.WriteError(w, core.Fail("validation_failed", "Provide a pull or job page and a nonempty question of at most 8 KiB.", http.StatusBadRequest))
		return
	}
	key, err := mutationKey(r)
	if err != nil {
		core.WriteError(w, err)
		return
	}
	name, link := pageAddress(r, scope.ProjectID, request.Page, request.PageID)
	mailbox := pageMailbox(scope.ProjectID)
	result, err := h.store.Mutate(r.Context(), scope, core.Mutation{Operation: "page_questions.ask", Target: "collection", Key: key, Request: request}, func(ctx context.Context, tx *sql.Tx) (any, error) {
		if err := checkPage(ctx, tx, scope.ProjectID, request.Page, request.PageID); err != nil {
			return nil, err
		}
		coordinator, _, err := resolveRecipient(ctx, tx, scope.ProjectID, CoordinatorRecipient)
		if err != nil {
			return nil, err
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
		} else {
			var last string
			if err := tx.QueryRowContext(ctx, `SELECT m.id FROM inbox_messages m WHERE m.project_id=?1 AND m.conversation_id=?2
 AND EXISTS(SELECT 1 FROM page_questions q WHERE q.project_id=?1 AND q.conversation_id=?2 AND q.page=?3 AND q.page_id=?4)
 ORDER BY m.sequence DESC LIMIT 1`, scope.ProjectID, conversation, request.Page, request.PageID).Scan(&last); err != nil {
				return nil, missing(err)
			}
			reply = last
		}
		body := fmt.Sprintf("Question from the %s page: %s\n\nPage: %s\nReply to this message, addressed to its sender (%s). The reply shows on that page to the person who asked.", name, request.Question, link, mailbox)
		if _, err := tx.ExecContext(ctx, `INSERT INTO inbox_messages(project_id,id,conversation_id,sender_worker_id,recipient_worker_id,reply_to_message_id,body,created_at,kind,question_state) VALUES(?,?,?,?,?,?,?,?,?,?)`,
			scope.ProjectID, id, conversation, mailbox, coordinator, reply, body, at, questionKind, questionOpen); err != nil {
			return nil, err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO inbox_recipient_state(project_id,message_id,worker_id) VALUES(?,?,?)`, scope.ProjectID, id, coordinator); err != nil {
			return nil, err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO page_questions(project_id,message_id,conversation_id,page,page_id,question) VALUES(?,?,?,?,?,?)`,
			scope.ProjectID, id, conversation, request.Page, request.PageID, request.Question); err != nil {
			return nil, err
		}
		if err := core.AppendEvent(ctx, tx, scope, "message.sent", id, 1, map[string]string{"conversation_id": conversation, "sender_worker_id": mailbox, "recipient_worker_id": coordinator}); err != nil {
			return nil, err
		}
		if err := pageQuestionChanged(ctx, tx, scope, conversation); err != nil {
			return nil, err
		}
		notice, err := core.NoticeForQuestion(ctx, tx, scope, coordinator)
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
	sequence   int64
}

type pageQuestion struct {
	ID          string `json:"id"`
	Question    string `json:"question"`
	State       string `json:"state"`
	CloseReason string `json:"close_reason,omitempty"`
	CreatedAt   string `json:"created_at"`
	// Replies sent after this question and before the next one in its conversation.
	Replies  []pageReply `json:"replies"`
	sequence int64
}

type pageConversation struct {
	ConversationID string         `json:"conversation_id"`
	Questions      []pageQuestion `json:"questions"`
}

type pageQuestions struct {
	ProjectID string `json:"project_id"`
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
		core.WriteError(w, core.Fail("validation_failed", "Select a pull or job page.", http.StatusBadRequest))
		return
	}
	result := pageQuestions{ProjectID: scope.ProjectID, Items: []pageConversation{}}
	err = h.store.Read(r.Context(), scope, func(ctx context.Context, tx *sql.Tx) error {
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
			item, truncated, err := readPageConversation(ctx, tx, scope.ProjectID, conversation)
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
// conversation, oldest first. Messages agents send each other in the same
// conversation are not addressed to the page and stay out.
func readPageConversation(ctx context.Context, tx *sql.Tx, project, conversation string) (pageConversation, bool, error) {
	item := pageConversation{ConversationID: conversation, Questions: []pageQuestion{}}
	rows, err := tx.QueryContext(ctx, `SELECT m.sequence,m.id,q.question,m.question_state,m.close_reason,m.created_at FROM page_questions q
 JOIN inbox_messages m ON m.project_id=q.project_id AND m.id=q.message_id
 WHERE q.project_id=? AND q.conversation_id=? ORDER BY m.sequence DESC LIMIT ?`, project, conversation, pageReplyLimit+1)
	if err != nil {
		return item, false, err
	}
	for rows.Next() {
		value := pageQuestion{Replies: []pageReply{}}
		if err := rows.Scan(&value.sequence, &value.ID, &value.Question, &value.State, &value.CloseReason, &value.CreatedAt); err != nil {
			rows.Close()
			return item, false, err
		}
		item.Questions = append([]pageQuestion{value}, item.Questions...)
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return item, false, err
	}
	truncated := len(item.Questions) > pageReplyLimit
	if truncated {
		item.Questions = item.Questions[1:]
	}
	rows, err = tx.QueryContext(ctx, `SELECT m.sequence,m.id,m.sender_worker_id,coalesce(w.name,m.sender_worker_id),m.body,m.created_at FROM inbox_messages m
 LEFT JOIN workers w ON w.project_id=m.project_id AND w.id=m.sender_worker_id
 WHERE m.project_id=? AND m.conversation_id=? AND m.recipient_worker_id=? AND m.origin_kind='worker' ORDER BY m.sequence DESC LIMIT ?`,
		project, conversation, pageMailbox(project), pageReplyLimit+1)
	if err != nil {
		return item, false, err
	}
	defer rows.Close()
	var replies []pageReply
	for rows.Next() {
		var reply pageReply
		if err := rows.Scan(&reply.sequence, &reply.ID, &reply.WorkerID, &reply.WorkerName, &reply.Body, &reply.CreatedAt); err != nil {
			return item, false, err
		}
		replies = append([]pageReply{reply}, replies...)
	}
	if err := rows.Err(); err != nil {
		return item, false, err
	}
	if len(replies) > pageReplyLimit {
		replies, truncated = replies[1:], true
	}
	for _, reply := range replies {
		for i := len(item.Questions) - 1; i >= 0; i-- {
			if item.Questions[i].sequence < reply.sequence {
				item.Questions[i].Replies = append(item.Questions[i].Replies, reply)
				break
			}
		}
	}
	return item, truncated, nil
}
