// Package inbox implements project-scoped durable messages and explicit receipt state.
package inbox

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/FireController-FireDevOps/FireController/internal/apiroutes"
	"github.com/FireController-FireDevOps/FireController/internal/core"
)

const (
	MaxBodyBytes = core.InboxMessageMaxBodyBytes
	PreviewRunes = 160
)

// Register adds the messages API to the shared authenticated application mux.
func Register(mux apiroutes.Registrar, store *core.Store) {
	h := &handler{store: store}
	apiroutes.Client(mux).HandleFunc("POST /api/v1/projects/{project_id}/messages", h.send)
	apiroutes.Client(mux).HandleFunc("GET /api/v1/projects/{project_id}/page-questions", h.readPageQuestions)
	apiroutes.Client(mux).HandleFunc("POST /api/v1/projects/{project_id}/page-questions", h.askPageQuestion)
	apiroutes.Private(mux).HandleFunc("POST /api/v1/projects/{project_id}/page-questions/read", h.markRepliesRead)
	apiroutes.Client(mux).HandleFunc("GET /api/v1/projects/{project_id}/roles", h.listRolesHTTP)
	apiroutes.Client(mux).HandleFunc("PUT /api/v1/projects/{project_id}/roles/{role}", h.setRoleHTTP)
	apiroutes.Client(mux).HandleFunc("GET /api/v1/projects/{project_id}/roles/{role}/history", h.roleHistoryHTTP)
	apiroutes.Client(mux).HandleFunc("GET /api/v1/projects/{project_id}/messages/{message_id}", originRead(h.readMessage))
	apiroutes.Client(mux).HandleFunc("GET /api/v1/projects/{project_id}/messages/{message_id}/delivery", originRead(h.readDelivery))
	apiroutes.Client(mux).HandleFunc("GET /api/v1/projects/{project_id}/inbox/{worker_id}", originRead(h.list))
	apiroutes.Client(mux).HandleFunc("GET /api/v1/projects/{project_id}/worker-inboxes", h.workerInboxes)
	apiroutes.Client(mux).HandleFunc("GET /api/v1/projects/{project_id}/outbox/{worker_id}", originRead(h.listOutbox))
	apiroutes.Client(mux).HandleFunc("GET /api/v1/projects/{project_id}/inbox/{worker_id}/snapshot", originRead(h.snapshot))
	apiroutes.Client(mux).HandleFunc("GET /api/v1/projects/{project_id}/inbox/{worker_id}/wake-digest", h.wakeDigest)
	apiroutes.Client(mux).HandleFunc("GET /api/v1/projects/{project_id}/conversations/{conversation_id}", originRead(h.conversation))
	apiroutes.Client(mux).HandleFunc("POST /api/v1/projects/{project_id}/messages/{message_id}/seen", h.seen)
	apiroutes.Client(mux).HandleFunc("POST /api/v1/projects/{project_id}/messages/{message_id}/ack", h.ack)
	apiroutes.Client(mux).HandleFunc("POST /api/v1/projects/{project_id}/messages/seen", h.seenBatch)
	apiroutes.Client(mux).HandleFunc("POST /api/v1/projects/{project_id}/messages/ack", h.ackBatch)
}

type handler struct{ store *core.Store }

type sendRequest struct {
	RecipientWorkerID string `json:"recipient_worker_id"`
	Body              string `json:"body"`
	ReplyToMessageID  string `json:"reply_to_message_id,omitempty"`
	Kind              string `json:"kind,omitempty"`
}

type receipt struct {
	ID             string `json:"id"`
	ConversationID string `json:"conversation_id"`
	Outcome        string `json:"outcome"`
	// RecipientWorkerID names the worker a role or job address resolved to;
	// omitted for messages sent to a named worker.
	RecipientWorkerID string             `json:"recipient_worker_id,omitempty"`
	WorkerNotice      *core.WorkerNotice `json:"worker_notice,omitempty"`
}

func (h *handler) send(w http.ResponseWriter, r *http.Request) {
	scope, err := apiroutes.Authorize(h.store, r)
	if err != nil {
		core.WriteError(w, err)
		return
	}
	if scope.WorkerID == "" {
		core.WriteError(w, core.Fail("validation_failed", "Select a sender with X-FC-Worker.", http.StatusBadRequest))
		return
	}
	if _, err := core.QueryKeys(r, "validation_failed"); err != nil {
		core.WriteError(w, err)
		return
	}
	var request sendRequest
	if err := core.ReadJSON(w, r, &request); err != nil {
		core.WriteError(w, err)
		return
	}
	if !cleanID(request.RecipientWorkerID) || (request.ReplyToMessageID != "" && !cleanID(request.ReplyToMessageID)) || strings.TrimSpace(request.Body) == "" || len(request.Body) > MaxBodyBytes || !utf8.ValidString(request.Body) {
		core.WriteError(w, core.Fail("validation_failed", "Provide a recipient, a nonempty body of at most 16 KiB, and an optional message ID to reply to.", http.StatusBadRequest))
		return
	}
	kind, questionState := request.Kind, ""
	switch kind {
	case "":
		kind = reportKind
	case reportKind:
	case questionKind:
		questionState = questionOpen
	default:
		core.WriteError(w, core.Fail("validation_failed", "Message kind must be report or question.", http.StatusBadRequest))
		return
	}
	key, err := mutationKey(r)
	if err != nil {
		core.WriteError(w, err)
		return
	}
	result, err := h.store.Mutate(r.Context(), scope, core.Mutation{Operation: "messages.send", Target: "collection", Key: key, Request: request}, func(ctx context.Context, tx *sql.Tx) (any, error) {
		if err := core.CheckActiveWorker(ctx, tx, scope.ProjectID, scope.WorkerID); err != nil {
			return nil, err
		}
		worker, alias, err := resolveRecipient(ctx, tx, scope.ProjectID, request.RecipientWorkerID)
		if err != nil {
			return nil, err
		}
		request.RecipientWorkerID = worker
		toPage := request.ReplyToMessageID != "" && worker == pageMailbox(scope.ProjectID)
		if !toPage {
			if err := core.CheckActiveWorker(ctx, tx, scope.ProjectID, request.RecipientWorkerID); err != nil {
				return nil, err
			}
		}
		id := core.NewID("msg")
		conversationID := core.NewID("conv")
		var through int64
		if request.ReplyToMessageID != "" {
			var origin string
			if err := tx.QueryRowContext(ctx, "SELECT conversation_id,origin_kind,sequence FROM inbox_messages WHERE project_id=? AND id=?", scope.ProjectID, request.ReplyToMessageID).Scan(&conversationID, &origin, &through); err != nil {
				return nil, missing(err)
			}
			if origin == "controller" {
				return nil, core.Fail("controller_message_one_way", "Controller notifications cannot receive replies; use normal project coordination for follow-up.", 409)
			}
			if toPage {
				asked, err := isPageQuestionConversation(ctx, tx, scope.ProjectID, conversationID)
				if err != nil {
					return nil, err
				}
				if !asked {
					return nil, core.CheckActiveWorker(ctx, tx, scope.ProjectID, worker)
				}
				// The page shows the reply. It has no inbox to answer from.
				kind, questionState = reportKind, ""
			}
		} else {
			if _, err := tx.ExecContext(ctx, "INSERT INTO inbox_conversations(project_id,id,root_message_id) VALUES(?,?,?)", scope.ProjectID, conversationID, id); err != nil {
				return nil, err
			}
		}
		var reply any
		if request.ReplyToMessageID != "" {
			reply = request.ReplyToMessageID
		}
		if _, err := tx.ExecContext(ctx, "INSERT INTO inbox_messages(project_id,id,conversation_id,sender_worker_id,recipient_worker_id,reply_to_message_id,body,created_at,kind,question_state) VALUES(?,?,?,?,?,?,?,?,?,?)", scope.ProjectID, id, conversationID, scope.WorkerID, request.RecipientWorkerID, reply, request.Body, time.Now().UTC().Format(time.RFC3339Nano), kind, questionState); err != nil {
			return nil, err
		}
		if _, err := tx.ExecContext(ctx, "INSERT INTO inbox_recipient_state(project_id,message_id,worker_id,seen,acknowledged) VALUES(?,?,?,?,?)", scope.ProjectID, id, request.RecipientWorkerID, toPage, toPage); err != nil {
			return nil, err
		}
		if err := core.AppendEvent(ctx, tx, scope, "message.sent", id, 1, map[string]string{"conversation_id": conversationID, "sender_worker_id": scope.WorkerID, "recipient_worker_id": request.RecipientWorkerID}); err != nil {
			return nil, err
		}
		if toPage {
			if err := recordPageReply(ctx, tx, scope, id, request.ReplyToMessageID); err != nil {
				return nil, err
			}
		} else if through != 0 {
			if err := answerQuestions(ctx, tx, scope, conversationID, request.RecipientWorkerID, through); err != nil {
				return nil, err
			}
		}
		if toPage {
			if err := pageQuestionChanged(ctx, tx, scope, conversationID); err != nil {
				return nil, err
			}
		}
		sent := receipt{ID: id, ConversationID: conversationID, Outcome: "sent"}
		if alias {
			sent.RecipientWorkerID = request.RecipientWorkerID
		}
		if !toPage {
			if sent.WorkerNotice, err = core.NoticeForMessage(ctx, tx, scope, request.RecipientWorkerID); err != nil {
				return nil, err
			}
		}
		return sent, nil
	})
	if err != nil {
		core.WriteError(w, err)
		return
	}
	result = h.store.WithUsageNotice(r, scope, request.RecipientWorkerID, result)
	core.WriteNoticeReceipt(w, r, http.StatusCreated, result)
}

type inboxItem struct {
	messageKindFields
	OriginKind        string `json:"origin_kind,omitempty"`
	ID                string `json:"id"`
	ConversationID    string `json:"conversation_id"`
	SenderWorkerID    string `json:"sender_worker_id"`
	RecipientWorkerID string `json:"recipient_worker_id"`
	Preview           string `json:"preview"`
	PreviewTruncated  bool   `json:"preview_truncated"`
	Seen              bool   `json:"seen"`
	Acknowledged      bool   `json:"acknowledged"`
	CreatedAt         string `json:"created_at"`
	// Attention carries a Controller notice's structured subject, so a worker
	// never has to copy IDs out of a cut preview. Present only on request.
	Attention *ItemAttention     `json:"attention,omitempty"`
	Forwarded *retirementForward `json:"forwarded_on_retirement,omitempty"`
	sequence  int64
}

type inboxPage struct {
	Items   []inboxItem `json:"items"`
	Cursor  string      `json:"cursor,omitempty"`
	HasMore bool        `json:"has_more"`
}

func (h *handler) list(w http.ResponseWriter, r *http.Request) {
	h.listMessages(w, r, incomingMessages)
}

func (h *handler) listMessages(w http.ResponseWriter, r *http.Request, direction messageDirection) {
	scope, err := apiroutes.Authorize(h.store, r)
	if err != nil {
		core.WriteError(w, err)
		return
	}
	keys := []string{"limit", "cursor", "unread", "unacknowledged", "newest", "attention", "attention_rounds"}
	if direction == incomingMessages {
		keys = append(keys, "summary", "from", "kind", "handled")
	}
	if _, err := core.QueryKeys(r, "validation_failed", keys...); err != nil {
		core.WriteError(w, err)
		return
	}
	// attention is opt-in so strict older clients never see the extra field.
	withAttention, err := boolFilter(r, "attention")
	if err != nil {
		core.WriteError(w, err)
		return
	}
	// attention_rounds also opts in to review-rounds notices (a newer kind).
	withRounds, err := boolFilter(r, "attention_rounds")
	if err != nil {
		core.WriteError(w, err)
		return
	}
	unread, err := boolFilter(r, "unread")
	if err != nil {
		core.WriteError(w, err)
		return
	}
	unacknowledged, err := boolFilter(r, "unacknowledged")
	if err != nil {
		core.WriteError(w, err)
		return
	}
	workerID := r.PathValue("worker_id")
	var exists int
	if err := h.store.DB().QueryRowContext(r.Context(), "SELECT 1 FROM workers WHERE project_id=? AND id=?", scope.ProjectID, workerID).Scan(&exists); err != nil {
		core.WriteError(w, missing(err))
		return
	}
	newest, err := boolFilter(r, "newest")
	if err != nil {
		core.WriteError(w, err)
		return
	}
	wantsSummary, err := boolFilter(r, "summary")
	if err != nil {
		core.WriteError(w, err)
		return
	}
	withSummary := wantsSummary && workerID == scope.WorkerID && core.IncludesControllerInbox(r.Context())
	filter := originFilter(r.Context(), inboxOrderFilter(workerID, unread, unacknowledged, newest))
	if direction == incomingMessages {
		if r, filter, err = selectInbox(r, filter); err != nil {
			core.WriteError(w, err)
			return
		}
	}
	if direction == outgoingMessages {
		filter = "outbox:" + strings.TrimPrefix(filter, "inbox:")
	}
	limit, after, err := h.page(r, scope, filter)
	if err != nil {
		core.WriteError(w, err)
		return
	}
	var page inboxPage
	var digest WakeDigest
	read := func(ctx context.Context, db queryer) error {
		var err error
		page, err = h.messagePage(ctx, db, scope, workerID, unread, unacknowledged, newest, filter, limit, after, direction)
		if err == nil && withAttention && direction == incomingMessages {
			err = attachAttention(ctx, db, scope.ProjectID, page.Items, withRounds)
		}
		if err != nil || !withSummary {
			return err
		}
		digest, err = ReadWakeDigest(ctx, db, scope.ProjectID, workerID, time.Now(), false)
		return err
	}
	if withSummary {
		err = h.store.Read(r.Context(), scope, func(ctx context.Context, tx *sql.Tx) error { return read(ctx, tx) })
	} else {
		err = read(r.Context(), h.store.DB())
	}
	if err != nil {
		core.WriteError(w, err)
		return
	}
	if withSummary {
		core.WriteJSON(w, http.StatusOK, struct {
			Summary       string `json:"summary"`
			OpenQuestions int    `json:"open_questions,omitempty"`
			inboxPage
		}{digest.SummaryLine(time.Now()), digest.OpenQuestions, page})
		return
	}
	core.WriteJSON(w, http.StatusOK, page)
}

type wakeInboxSnapshotKey struct{}

type inboxSnapshot struct {
	Inbox       inboxPage `json:"inbox"`
	EventCursor string    `json:"event_cursor"`
}

func (h *handler) snapshot(w http.ResponseWriter, r *http.Request) {
	scope, err := apiroutes.Authorize(h.store, r)
	if err != nil {
		core.WriteError(w, err)
		return
	}
	workerID := r.PathValue("worker_id")
	if scope.WorkerID == "" || workerID != scope.WorkerID {
		core.WriteError(w, core.Fail("forbidden", "Select this inbox recipient with X-FC-Worker.", http.StatusForbidden))
		return
	}
	if _, err := core.QueryKeys(r, "validation_failed", "limit", "cursor", "unread", "unacknowledged", "newest", "from", "kind", "handled", "wake_only"); err != nil {
		core.WriteError(w, err)
		return
	}
	unread, err := boolFilter(r, "unread")
	if err != nil {
		core.WriteError(w, err)
		return
	}
	unacknowledged, err := boolFilter(r, "unacknowledged")
	if err != nil {
		core.WriteError(w, err)
		return
	}
	newest, err := boolFilter(r, "newest")
	if err != nil {
		core.WriteError(w, err)
		return
	}
	filter := originFilter(r.Context(), inboxOrderFilter(workerID, unread, unacknowledged, newest))
	if r, filter, err = selectInbox(r, filter); err != nil {
		core.WriteError(w, err)
		return
	}
	wakeOnly, err := boolFilter(r, "wake_only")
	if err != nil {
		core.WriteError(w, err)
		return
	}
	if wakeOnly {
		r = r.WithContext(context.WithValue(r.Context(), wakeInboxSnapshotKey{}, true))
		filter += ":wake"
	}
	limit, after, err := h.page(r, scope, filter)
	if err != nil {
		core.WriteError(w, err)
		return
	}
	var result inboxSnapshot
	err = h.store.Read(r.Context(), scope, func(ctx context.Context, tx *sql.Tx) error {
		if err := checkInboxWorker(ctx, tx, scope.ProjectID, workerID); err != nil {
			return err
		}
		page, err := h.inboxPage(ctx, tx, scope, workerID, unread, unacknowledged, newest, filter, limit, after)
		if err != nil {
			return err
		}
		cursor, err := h.store.MessageEventCursor(ctx, tx, scope)
		if err != nil {
			return err
		}
		result = inboxSnapshot{Inbox: page, EventCursor: cursor}
		return nil
	})
	if err != nil {
		core.WriteError(w, err)
		return
	}
	core.WriteJSON(w, http.StatusOK, result)
}

type queryer interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

func checkInboxWorker(ctx context.Context, db queryer, projectID, workerID string) error {
	var exists int
	if err := db.QueryRowContext(ctx, "SELECT 1 FROM workers WHERE project_id=? AND id=?", projectID, workerID).Scan(&exists); err != nil {
		return missing(err)
	}
	return nil
}

func (h *handler) inboxPage(ctx context.Context, db queryer, scope core.Scope, workerID string, unread, unacknowledged, newest bool, filter string, limit int, after int64) (inboxPage, error) {
	return h.messagePage(ctx, db, scope, workerID, unread, unacknowledged, newest, filter, limit, after, incomingMessages)
}

func messagePageSQL(ctx context.Context, projectID, workerID string, unread, unacknowledged, newest bool, limit int, after int64, direction messageDirection, imports bool) (string, []any) {
	workerColumn := "m.recipient_worker_id"
	if direction == outgoingMessages {
		workerColumn = "m.sender_worker_id"
	}
	pendingInbox := direction == incomingMessages && (unread || unacknowledged)
	projected := direction == outgoingMessages && (unread || unacknowledged)
	query := `SELECT m.sequence,m.id,m.conversation_id,COALESCE(m.sender_worker_id,''),m.recipient_worker_id,m.body,m.created_at,s.seen,s.acknowledged,m.origin_kind,` + forwardingProjection + `,` + messageKindProjection(imports)
	if projected {
		query += ",m.outbox_state"
	}
	query += ` FROM inbox_messages m`
	if pendingInbox {
		query += " INDEXED BY inbox_recipient_pending"
	}
	query += ` LEFT JOIN inbox_recipient_state s ON s.project_id=m.project_id AND s.message_id=m.id AND s.worker_id=m.recipient_worker_id` + latestForwardingJoin + ` WHERE m.project_id=? AND ` + workerColumn + `=?`
	args := []any{projectID, workerID}
	if projected {
		// Sender-scoped pages cannot include Controller-origin messages, which
		// have no sender. Match the partial index predicate literally.
		if unread {
			query += " AND " + outboxUnreadWhere
		} else {
			query += " AND " + outboxUnacknowledgedWhere
		}
	} else if !core.IncludesControllerInbox(ctx) {
		query += " AND m.origin_kind='worker'"
	}
	if after > 0 {
		if newest {
			query += " AND m.sequence<?"
		} else {
			query += " AND m.sequence>?"
		}
		args = append(args, after)
	}
	if !projected && unread {
		query += " AND COALESCE(s.seen,0)=0"
	}
	if pendingInbox {
		query += " AND " + waitingDelivery
	}
	if pendingInbox && core.IncludesControllerInbox(ctx) {
		query += " AND " + currentNotice
	}
	if direction == incomingMessages {
		query += inboxSelectionFrom(ctx).sql()
	}
	if wakeOnly, _ := ctx.Value(wakeInboxSnapshotKey{}).(bool); wakeOnly {
		query += ` AND (f.sequence IS NOT NULL OR NOT EXISTS (
 SELECT 1 FROM inbox_branch_notices c WHERE c.project_id=m.project_id AND c.message_id=m.id AND (c.quiet=1 OR c.inactive=1)))`
	}
	if newest {
		query += " ORDER BY m.sequence DESC LIMIT ?"
	} else {
		query += " ORDER BY m.sequence ASC LIMIT ?"
	}
	args = append(args, limit+1)
	return query, args
}

func (h *handler) messagePage(ctx context.Context, db queryer, scope core.Scope, workerID string, unread, unacknowledged, newest bool, filter string, limit int, after int64, direction messageDirection) (inboxPage, error) {
	projected := direction == outgoingMessages && (unread || unacknowledged)
	imports, err := importedMessagesInstalled(ctx, db)
	if err != nil {
		return inboxPage{}, storedMessagesUnavailable(direction)
	}
	query, args := messagePageSQL(ctx, scope.ProjectID, workerID, unread, unacknowledged, newest, limit, after, direction, imports)
	rows, err := db.QueryContext(ctx, query, args...)
	if err != nil {
		return inboxPage{}, err
	}
	defer rows.Close()
	page := inboxPage{Items: make([]inboxItem, 0, limit)}
	for rows.Next() {
		var item inboxItem
		var forwarded retirementForward
		var body string
		var projection int
		fields := []any{&item.sequence, &item.ID, &item.ConversationID, &item.SenderWorkerID, &item.RecipientWorkerID, &body, &item.CreatedAt, &item.Seen, &item.Acknowledged, &item.OriginKind, &forwarded.FromWorkerID, &forwarded.ActorWorkerID, &forwarded.ActorID}
		fields = append(fields, item.scanFields()...)
		if projected {
			fields = append(fields, &projection)
		}
		if err := rows.Scan(fields...); err != nil {
			return inboxPage{}, storedMessagesUnavailable(direction)
		}
		item.OriginKind = wireOrigin(item.OriginKind)
		item.Forwarded = forwarded.marker()
		valid := validStoredInbox(item, body, workerID)
		if direction == outgoingMessages {
			valid = item.SenderWorkerID == workerID && cleanID(item.RecipientWorkerID) && utf8.ValidString(item.RecipientWorkerID) && validStoredInbox(item, body, item.RecipientWorkerID)
		}
		if projected {
			expected := 1
			if item.Acknowledged {
				expected = 3
			} else if item.Seen {
				expected = 2
			}
			valid = valid && projection == expected
		}
		if !valid || !item.messageKindFields.valid(item.OriginKind) {
			return inboxPage{}, storedMessagesUnavailable(direction)
		}
		item.Preview, item.PreviewTruncated = preview(body)
		page.Items = append(page.Items, item)
	}
	if err := rows.Err(); err != nil {
		return inboxPage{}, err
	}
	if len(page.Items) > limit {
		page.HasMore = true
		page.Items = page.Items[:limit]
		page.Cursor = h.store.Cursor(scope, filter, strconv.FormatInt(page.Items[len(page.Items)-1].sequence, 10))
	}
	return page, nil
}

type message struct {
	messageKindFields
	OriginKind        string             `json:"origin_kind,omitempty"`
	ID                string             `json:"id"`
	ConversationID    string             `json:"conversation_id"`
	SenderWorkerID    string             `json:"sender_worker_id"`
	RecipientWorkerID string             `json:"recipient_worker_id"`
	ReplyToMessageID  string             `json:"reply_to_message_id,omitempty"`
	Body              string             `json:"body"`
	CreatedAt         string             `json:"created_at"`
	Forwarded         *retirementForward `json:"forwarded_on_retirement,omitempty"`
	sequence          int64
	unseen            bool
}

type conversationPage struct {
	ConversationID string    `json:"conversation_id"`
	RootMessageID  string    `json:"root_message_id"`
	Items          []message `json:"items"`
	Cursor         string    `json:"cursor,omitempty"`
	HasMore        bool      `json:"has_more"`
}

// The typed client and MCP each accept 4 MiB. Reserve 8 KiB for the signed
// cursor (up to 4096 bytes), two escaped IDs, field names and final newline.
const conversationItemsBytes = (4 << 20) - (8 << 10)

func (h *handler) conversation(w http.ResponseWriter, r *http.Request) {
	scope, err := apiroutes.Authorize(h.store, r)
	if err != nil {
		core.WriteError(w, err)
		return
	}
	if _, err := core.QueryKeys(r, "validation_failed", "limit", "cursor"); err != nil {
		core.WriteError(w, err)
		return
	}
	id := r.PathValue("conversation_id")
	filter := originFilter(r.Context(), "conversation:"+id)
	limit, after, err := h.page(r, scope, filter)
	if err != nil {
		core.WriteError(w, err)
		return
	}
	page := conversationPage{ConversationID: id, Items: make([]message, 0, limit)}
	if err := h.store.DB().QueryRowContext(r.Context(), "SELECT c.root_message_id FROM inbox_conversations c JOIN inbox_messages m ON m.project_id=c.project_id AND m.id=c.root_message_id WHERE c.project_id=? AND c.id=?"+originSQL(r.Context(), "m."), scope.ProjectID, id).Scan(&page.RootMessageID); err != nil {
		core.WriteError(w, missing(err))
		return
	}
	imports, err := importedMessagesInstalled(r.Context(), h.store.DB())
	if err != nil {
		core.WriteError(w, err)
		return
	}
	rows, err := h.store.DB().QueryContext(r.Context(), `SELECT m.sequence,m.id,m.conversation_id,COALESCE(m.sender_worker_id,''),m.recipient_worker_id,COALESCE(m.reply_to_message_id,''),m.body,m.created_at,m.origin_kind,`+forwardingProjection+`,`+messageKindProjection(imports)+`,m.outbox_state=1 FROM inbox_messages m`+latestForwardingJoin+` WHERE m.project_id=? AND m.conversation_id=?`+originSQL(r.Context(), "m.")+` AND m.sequence>? ORDER BY m.sequence ASC LIMIT ?`, scope.ProjectID, id, after, limit+1)
	if err != nil {
		core.WriteError(w, err)
		return
	}
	defer rows.Close()
	remaining := conversationItemsBytes
	for rows.Next() {
		var item message
		var forwarded retirementForward
		fields := []any{&item.sequence, &item.ID, &item.ConversationID, &item.SenderWorkerID, &item.RecipientWorkerID, &item.ReplyToMessageID, &item.Body, &item.CreatedAt, &item.OriginKind, &forwarded.FromWorkerID, &forwarded.ActorWorkerID, &forwarded.ActorID}
		if err := rows.Scan(append(append(fields, item.scanFields()...), &item.unseen)...); err != nil {
			core.WriteError(w, err)
			return
		}
		item.OriginKind = wireOrigin(item.OriginKind)
		item.Forwarded = forwarded.marker()
		if !item.messageKindFields.valid(item.OriginKind) || !validMessageOrigin(item.OriginKind, item.SenderWorkerID) || item.OriginKind == "controller" && (item.ID != page.RootMessageID || item.ReplyToMessageID != "") {
			core.WriteError(w, core.Fail("storage_unavailable", "Stored conversation origin is unavailable.", 500))
			return
		}
		if err := item.checkContent(); err != nil {
			core.WriteError(w, err)
			return
		}
		// Escaping a body can multiply its size by six. Only mark reports
		// seen if they fit on this page, including the comma between items.
		encoded, err := json.Marshal(item)
		if err != nil || len(encoded)+1 > conversationItemsBytes {
			core.WriteError(w, core.Fail("storage_unavailable", "Stored conversation item is too large.", 500))
			return
		}
		remaining -= len(encoded) + 1
		if len(page.Items) == limit || remaining < 0 {
			page.HasMore = true
			break
		}
		page.Items = append(page.Items, item)
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		core.WriteError(w, err)
		return
	}
	if page.HasMore {
		page.Cursor = h.store.Cursor(scope, filter, strconv.FormatInt(page.Items[len(page.Items)-1].sequence, 10))
	}
	if err := h.markReadReports(r, scope, page.Items); err != nil {
		core.WriteError(w, err)
		return
	}
	core.WriteJSON(w, http.StatusOK, page)
}

func (h *handler) seen(w http.ResponseWriter, r *http.Request) { h.transition(w, r, false) }
func (h *handler) ack(w http.ResponseWriter, r *http.Request)  { h.transition(w, r, true) }

func (h *handler) transition(w http.ResponseWriter, r *http.Request, ack bool) {
	scope, err := apiroutes.Authorize(h.store, r)
	if err != nil {
		core.WriteError(w, err)
		return
	}
	if _, err := core.QueryKeys(r, "validation_failed"); err != nil {
		core.WriteError(w, err)
		return
	}
	var request struct {
		CloseReason *string `json:"close_reason,omitempty"`
	}
	if ack {
		err = core.ReadJSON(w, r, &request)
	} else {
		err = core.ReadJSON(w, r, &struct{}{})
	}
	if err != nil {
		core.WriteError(w, err)
		return
	}
	var reason string
	if request.CloseReason != nil {
		reason = strings.TrimSpace(*request.CloseReason)
		if !cleanCloseReason(reason) {
			core.WriteError(w, core.Fail("validation_failed", "The close reason must be nonblank and at most 512 UTF-8 bytes.", http.StatusBadRequest))
			return
		}
	}
	if !cleanID(scope.WorkerID) {
		core.WriteError(w, core.Fail("validation_failed", "Select the recipient with X-FC-Worker.", http.StatusBadRequest))
		return
	}
	id := r.PathValue("message_id")
	operation, outcome := "messages.seen", "seen"
	if ack {
		operation, outcome = "messages.ack", "acknowledged"
	}
	key, err := mutationKey(r)
	if err != nil {
		core.WriteError(w, err)
		return
	}
	result, err := h.store.Mutate(r.Context(), scope, core.Mutation{Operation: operation, Target: id, Key: key, Request: request}, func(ctx context.Context, tx *sql.Tx) (any, error) {
		delivery, err := loadRecipientReceipt(ctx, tx, scope, id)
		if err != nil {
			return nil, err
		}
		if delivery.recipient != scope.WorkerID {
			return nil, core.Fail("forbidden", "Only the message recipient can change receipt state.", http.StatusForbidden)
		}
		result := receipt{ID: id, ConversationID: delivery.conversation, Outcome: "unchanged"}
		if ack && delivery.kind == questionKind {
			// The reply already handled an answered question, so a plain
			// acknowledgement after it changes nothing.
			if request.CloseReason == nil && delivery.questionState == questionOpen {
				return nil, core.Fail("question_requires_resolution", "Reply to the question or close it as obsolete with a reason.", http.StatusConflict)
			}
			if delivery.questionState == questionOpen {
				if err := delivery.resolveQuestion(ctx, tx, scope, id, closed, reason); err != nil {
					return nil, err
				}
				if asked, err := isPageQuestionConversation(ctx, tx, scope.ProjectID, delivery.conversation); err != nil {
					return nil, err
				} else if asked {
					if err := pageQuestionChanged(ctx, tx, scope, delivery.conversation); err != nil {
						return nil, err
					}
				}
				result.Outcome = "closed"
			}
			return result, nil
		}
		if request.CloseReason != nil {
			return nil, core.Fail("validation_failed", "A close reason is only accepted for a question.", http.StatusBadRequest)
		}
		changed, err := delivery.change(ctx, tx, scope, id, ack)
		if changed {
			result.Outcome = outcome
		}
		return result, err
	})
	if err != nil {
		core.WriteError(w, err)
		return
	}
	core.WriteJSON(w, http.StatusOK, json.RawMessage(result))
}

func (h *handler) page(r *http.Request, scope core.Scope, filter string) (int, int64, error) {
	limit, err := core.PageLimit(r)
	if err != nil {
		return 0, 0, err
	}
	after, err := h.store.ParseCursor(scope, filter, r.URL.Query().Get("cursor"))
	if err != nil {
		return 0, 0, err
	}
	var sequence int64
	if after != "" {
		sequence, err = strconv.ParseInt(after, 10, 64)
		if err != nil || sequence < 1 {
			return 0, 0, core.Fail("validation_failed", "Use a valid cursor from this list.", http.StatusBadRequest)
		}
	}
	return limit, sequence, nil
}

func cleanID(value string) bool {
	return value != "" && value == strings.TrimSpace(value) && len(value) <= 256
}

func mutationKey(r *http.Request) (string, error) {
	return core.IdempotencyKey(r, "validation_failed")
}

func missing(err error) error {
	if errors.Is(err, sql.ErrNoRows) {
		return core.Fail("not_found", "The selected resource does not exist in this project.", http.StatusNotFound)
	}
	return err
}

func preview(body string) (string, bool) {
	// Stop at the first omitted rune and keep only the visible bytes alive.
	count := 0
	for offset := range body {
		if count == PreviewRunes {
			return strings.Clone(body[:offset]), true
		}
		count++
	}
	return body, false
}

func boolFilter(r *http.Request, key string) (bool, error) {
	values, present := r.URL.Query()[key]
	if !present {
		return false, nil
	}
	if len(values) == 1 {
		switch values[0] {
		case "true":
			return true, nil
		case "false":
			return false, nil
		}
	}
	return false, core.Fail("validation_failed", "Inbox filters must be true or false.", http.StatusBadRequest)
}
