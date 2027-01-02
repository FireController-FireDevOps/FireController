// Package client provides explicitly bound service calls.
package client

import (
	"github.com/FireController-FireDevOps/FireController/internal/jobblocker"
	"github.com/FireController-FireDevOps/FireController/internal/workerview"
)

type Error struct {
	Code           string `json:"code"`
	Message        string `json:"message"`
	Action         string `json:"action"`
	Details        any    `json:"details,omitempty"`
	RequestID      string `json:"request_id,omitempty"`
	OutcomeUnknown bool   `json:"outcome_unknown,omitempty"`
	Status         int    `json:"-"`
}

func (e *Error) Error() string { return e.Message }

type CreateJobRequest struct {
	Title    string `json:"title"`
	Brief    string `json:"brief"`
	WorkerID string `json:"worker_id"`
	Status   string `json:"status"`
	// DoneWhen says what finished means; NeedsCheck asks a chat that
	// didn't build it to confirm it before the job can finish.
	DoneWhen   string `json:"done_when,omitempty"`
	NeedsCheck bool   `json:"needs_check,omitempty"`
	// ApprovedWork is what the user said yes to and isn't finished.
	ApprovedWork string `json:"approved_work,omitempty"`
	// AskedBy is the person who asked for the job, by name or ID.
	AskedBy string `json:"asked_by,omitempty"`
	// ShowVisitors lets signed-out visitors see the job. Left out, it is hidden.
	ShowVisitors bool `json:"show_visitors,omitempty"`
}

// ShowVisitorsHint helps whoever creates a job decide about ShowVisitors.
const ShowVisitorsHint = "Can visitors see this job's title and What changed notes? false if they cover security, sign-ins, servers, backups or someone's own computer; otherwise true. Left out on a new job, it stays hidden."

type UpdateJobRequest struct {
	ExpectedRevision    int64             `json:"expected_revision"`
	Title               *string           `json:"title,omitempty"`
	Brief               *string           `json:"brief,omitempty"`
	WorkerID            *string           `json:"worker_id,omitempty"`
	Status              *string           `json:"status,omitempty"`
	Progress            *ProgressPatch    `json:"progress,omitempty"`
	AddBlocker          *jobblocker.Input `json:"add_blocker,omitempty"`
	ClearBlocker        *jobblocker.Clear `json:"clear_blocker,omitempty"`
	QuietTimeoutSeconds *int              `json:"quiet_timeout_seconds,omitempty"`
	WhatChanged         *WhatChanged      `json:"what_changed,omitempty"`
	DoneWhen            *string           `json:"done_when,omitempty"`
	NeedsCheck          *bool             `json:"needs_check,omitempty"`
	Result              *JobResultInput   `json:"result,omitempty"`
	Check               *JobCheckInput    `json:"check,omitempty"`
	ApprovedWork        *string           `json:"approved_work,omitempty"`
	// CheckOffReason goes with NeedsCheck false.
	CheckOffReason *string `json:"check_off_reason,omitempty"`
	// AskedBy names the person who asked for the job. Empty clears it.
	AskedBy *string `json:"asked_by,omitempty"`
	// ShowVisitors shows the job to signed-out visitors, or hides it.
	ShowVisitors *bool `json:"show_visitors,omitempty"`
	// Dropped closes a job that won't be done.
	Dropped *JobDropInput `json:"dropped,omitempty"`
}

// WhatChanged is the job's shareable summary, written with a job edit.
type WhatChanged struct {
	Title string `json:"title"`
	Body  string `json:"body"`
	// ExpectedRevision optionally guards the summary itself: the job read's
	// summary_revision. Omitted, only the job revision guards the edit.
	ExpectedRevision *int64 `json:"expected_revision,omitempty"`
	// Size is big, small, or none for nothing to see. A new title needs one.
	Size string `json:"size,omitempty"`
}

type SendMessageRequest struct {
	RecipientWorkerID string `json:"recipient_worker_id"`
	Body              string `json:"body"`
	ReplyToMessageID  string `json:"reply_to_message_id,omitempty"`
	Kind              string `json:"kind,omitempty"`
}

// WorkerNotice says the worker just given a job or message won't act on it
// soon: State is "paused", "no_wake_location" or "out_of_usage".
type WorkerNotice struct {
	WorkerID string `json:"worker_id"`
	State    string `json:"state"`
	Reason   string `json:"reason,omitempty"`
	Message  string `json:"message"`
}

type JobReceipt struct {
	ID           string        `json:"id"`
	Outcome      string        `json:"outcome"`
	Revision     int64         `json:"revision"`
	WorkerNotice *WorkerNotice `json:"worker_notice,omitempty"`
}

type MessageReceipt struct {
	ID             string `json:"id"`
	ConversationID string `json:"conversation_id"`
	Outcome        string `json:"outcome"`
	// RecipientWorkerID names the worker a message sent to a role or job
	// reached.
	RecipientWorkerID string        `json:"recipient_worker_id,omitempty"`
	WorkerNotice      *WorkerNotice `json:"worker_notice,omitempty"`
}

type PageOptions struct {
	Limit  int
	Cursor string
}
type JobFilter struct{ WorkerID, Status string }

// InboxFilter selects an inbox page. Unacknowledged selects pending messages,
// including seen open questions. Attention includes each controller notice's
// structured subject (PR, lane, operation and evidence IDs).
type InboxFilter struct{ Unread, Unacknowledged, Newest, Attention bool }
type Page[T any] struct {
	Items   []T    `json:"items"`
	Cursor  string `json:"cursor"`
	HasMore bool   `json:"has_more"`
}

// InboxListPage adds the acting worker's pending digest to a bounded inbox list.
type InboxListPage struct {
	Summary       string      `json:"summary,omitempty"`
	OpenQuestions int         `json:"open_questions,omitempty"`
	Items         []InboxItem `json:"items"`
	Cursor        string      `json:"cursor"`
	HasMore       bool        `json:"has_more"`
}

type Worker struct {
	Management *workerview.Management `json:"management,omitempty"`
	Retired    bool                   `json:"retired,omitempty"`
	ID         string                 `json:"id"`
	ProjectID  string                 `json:"project_id"`
	Name       string                 `json:"name"`
	WorkerType string                 `json:"worker_type,omitempty"`
}
type JobSummary struct {
	ID                string   `json:"id"`
	Title             string   `json:"title"`
	WorkerID          string   `json:"worker_id"`
	Status            string   `json:"status"`
	Revision          int64    `json:"revision"`
	ProgressSummary   string   `json:"progress_summary"`
	Blocker           string   `json:"blocker"`
	ProgressTruncated bool     `json:"progress_truncated"`
	BlockerTruncated  bool     `json:"blocker_truncated"`
	Work              *JobWork `json:"work,omitempty"`
	// ClosedAs is done or dropped; empty when open or closed before jobs said how.
	ClosedAs   string `json:"closed_as,omitempty"`
	DropReason string `json:"drop_reason,omitempty"`
}
type Job struct {
	ID                  string              `json:"id"`
	ProjectID           string              `json:"project_id"`
	Title               string              `json:"title"`
	Brief               string              `json:"brief"`
	WorkerID            string              `json:"worker_id"`
	Status              string              `json:"status"`
	Revision            int64               `json:"revision"`
	CreatedAt           string              `json:"created_at"`
	UpdatedAt           string              `json:"updated_at"`
	Progress            Progress            `json:"progress"`
	Checklist           JobChecklistSummary `json:"checklist"`
	Notes               Page[NoteSummary]   `json:"notes"`
	Blockers            []jobblocker.Entry  `json:"blockers"`
	QuietTimeoutSeconds int                 `json:"quiet_timeout_seconds"`
	CreatedBy           *JobWriter          `json:"created_by,omitempty"`
	InstructionsBy      *JobWriter          `json:"instructions_by,omitempty"`
	Questions           []JobQuestion       `json:"questions,omitempty"`
	Files               []JobFile           `json:"files,omitempty"`
	Finish              *JobFinish          `json:"finish,omitempty"`
	Work                *JobWork            `json:"work,omitempty"`
	SummaryRevision     *int64              `json:"summary_revision,omitempty"`
	AskedBy             *Person             `json:"asked_by,omitempty"`
	ShowVisitors        *bool               `json:"show_visitors,omitempty"`
}

// JobWriter says who created a job or last changed its brief: the project's
// coordinator, other_worker, or unknown when no worker was recorded.
type JobWriter struct {
	Writer   string `json:"writer"`
	WorkerID string `json:"worker_id,omitempty"`
}

// JobState is immutable job history. Older source states may lack progress;
// that absence does not describe the current job.
type JobState struct {
	ID                  string                 `json:"id"`
	ProjectID           string                 `json:"project_id"`
	Title               string                 `json:"title"`
	Brief               string                 `json:"brief"`
	WorkerID            string                 `json:"worker_id"`
	Status              string                 `json:"status"`
	Revision            int64                  `json:"revision"`
	CreatedAt           string                 `json:"created_at"`
	UpdatedAt           string                 `json:"updated_at"`
	Progress            *Progress              `json:"progress,omitempty"`
	Blockers            []jobblocker.Entry     `json:"blockers,omitempty"`
	QuietTimeoutSeconds int                    `json:"quiet_timeout_seconds,omitempty"`
	ClearedBlocker      *jobblocker.Resolution `json:"cleared_blocker,omitempty"`
}
type JobHistoryEntry struct {
	Revision  int64    `json:"revision"`
	ActorID   string   `json:"actor_id"`
	State     JobState `json:"state"`
	CreatedAt string   `json:"created_at"`
}
type RetirementForward struct {
	FromWorkerID  string `json:"from_worker_id"`
	ActorWorkerID string `json:"actor_worker_id,omitempty"`
	ActorID       string `json:"actor_id"`
}

type InboxItem struct {
	Forwarded         *RetirementForward `json:"forwarded_on_retirement,omitempty"`
	OriginKind        MessageOrigin      `json:"origin_kind,omitempty"`
	Kind              string             `json:"kind"`
	QuestionState     string             `json:"question_state,omitempty"`
	CloseReason       string             `json:"close_reason,omitempty"`
	HistoricalImport  bool               `json:"historical_import,omitempty"`
	ID                string             `json:"id"`
	ConversationID    string             `json:"conversation_id"`
	SenderWorkerID    string             `json:"sender_worker_id"`
	RecipientWorkerID string             `json:"recipient_worker_id"`
	Preview           string             `json:"preview"`
	PreviewTruncated  bool               `json:"preview_truncated"`
	Seen              bool               `json:"seen"`
	Acknowledged      bool               `json:"acknowledged"`
	CreatedAt         string             `json:"created_at"`
	Attention         *InboxAttention    `json:"attention,omitempty"`
}

// InboxAttention is a Controller notice's structured subject, so callers never
// copy identifiers out of a cut preview.
type InboxAttention struct {
	Kind        string `json:"kind"`
	PullNumber  int64  `json:"pull_number,omitempty"`
	Lane        string `json:"lane,omitempty"`
	OperationID string `json:"operation_id,omitempty"`
	EvidenceID  string `json:"evidence_id,omitempty"`
	Inactive    bool   `json:"inactive,omitempty"`
}
type Message struct {
	Forwarded         *RetirementForward `json:"forwarded_on_retirement,omitempty"`
	OriginKind        MessageOrigin      `json:"origin_kind,omitempty"`
	Kind              string             `json:"kind"`
	QuestionState     string             `json:"question_state,omitempty"`
	CloseReason       string             `json:"close_reason,omitempty"`
	HistoricalImport  bool               `json:"historical_import,omitempty"`
	ID                string             `json:"id"`
	ConversationID    string             `json:"conversation_id"`
	SenderWorkerID    string             `json:"sender_worker_id"`
	RecipientWorkerID string             `json:"recipient_worker_id"`
	ReplyToMessageID  string             `json:"reply_to_message_id,omitempty"`
	Body              string             `json:"body"`
	CreatedAt         string             `json:"created_at"`
}
type ConversationPage struct {
	ConversationID string    `json:"conversation_id"`
	RootMessageID  string    `json:"root_message_id"`
	Items          []Message `json:"items"`
	Cursor         string    `json:"cursor"`
	HasMore        bool      `json:"has_more"`
}
