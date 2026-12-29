// Package client provides explicitly bound service calls.
package client

import "github.com/FireController-FireDevOps/FireController/internal/workerview"

import "github.com/FireController-FireDevOps/FireController/internal/jobblocker"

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
}

// WhatChanged is an explicitly authored summary update. Both values are required.
// Supply the current summary revision to prevent overwriting another summary
// edit. Omission retains legacy last-write-wins behavior for the summary.
type WhatChanged struct {
	Title            *string `json:"title"`
	Body             *string `json:"body"`
	ExpectedRevision *int64  `json:"expected_revision,omitempty"`
}

type UpdateJobRequest struct {
	WhatChanged      *WhatChanged   `json:"what_changed,omitempty"`
	ExpectedRevision int64          `json:"expected_revision"`
	Title            *string        `json:"title,omitempty"`
	Brief            *string        `json:"brief,omitempty"`
	WorkerID         *string        `json:"worker_id,omitempty"`
	Status           *string        `json:"status,omitempty"`
	Progress         *ProgressPatch `json:"progress,omitempty"`
	// BlockedBy replaces the job ids that block this job; an empty list clears it.
	BlockedBy    *[]string         `json:"blocked_by,omitempty"`
	AddBlocker   *jobblocker.Input `json:"add_blocker,omitempty"`
	ClearBlocker *jobblocker.Clear `json:"clear_blocker,omitempty"`
}

type SendMessageRequest struct {
	RecipientWorkerID string `json:"recipient_worker_id"`
	Body              string `json:"body"`
	ReplyToMessageID  string `json:"reply_to_message_id,omitempty"`
}

type JobReceipt struct {
	ID       string `json:"id"`
	Outcome  string `json:"outcome"`
	Revision int64  `json:"revision"`
}

type MessageReceipt struct {
	RecipientWorkerID string `json:"recipient_worker_id,omitempty"`
	ID                string `json:"id"`
	ConversationID    string `json:"conversation_id"`
	Outcome           string `json:"outcome"`
}

type PageOptions struct {
	Limit  int
	Cursor string
}
type JobFilter struct{ WorkerID, Status string }
type InboxFilter struct{ Unread, Unacknowledged, Attention, Newest bool }
type Page[T any] struct {
	Items   []T    `json:"items"`
	Cursor  string `json:"cursor"`
	HasMore bool   `json:"has_more"`
}
type Worker struct {
	Management *workerview.Management `json:"management,omitempty"`
	Retired    bool                   `json:"retired,omitempty"`
	ID         string                 `json:"id"`
	ProjectID  string                 `json:"project_id"`
	Name       string                 `json:"name"`
}
type JobSummary struct {
	ID                string `json:"id"`
	Title             string `json:"title"`
	WorkerID          string `json:"worker_id"`
	Status            string `json:"status"`
	Revision          int64  `json:"revision"`
	ProgressSummary   string `json:"progress_summary"`
	Blocker           string `json:"blocker"`
	ProgressTruncated bool   `json:"progress_truncated"`
	BlockerTruncated  bool   `json:"blocker_truncated"`
}
type Job struct {
	ID        string              `json:"id"`
	ProjectID string              `json:"project_id"`
	Title     string              `json:"title"`
	Brief     string              `json:"brief"`
	WorkerID  string              `json:"worker_id"`
	Status    string              `json:"status"`
	Revision  int64               `json:"revision"`
	CreatedAt string              `json:"created_at"`
	UpdatedAt string              `json:"updated_at"`
	Progress  Progress            `json:"progress"`
	Checklist JobChecklistSummary `json:"checklist"`
	Notes     Page[NoteSummary]   `json:"notes"`
	// BlockedBy lists job ids this job waits on; absent from older servers.
	BlockedBy []string `json:"blocked_by,omitzero"`
}

// JobState is immutable job history. Older source states may lack progress;
// that absence does not describe the current job.
type JobState struct {
	ID        string    `json:"id"`
	ProjectID string    `json:"project_id"`
	Title     string    `json:"title"`
	Brief     string    `json:"brief"`
	WorkerID  string    `json:"worker_id"`
	Status    string    `json:"status"`
	Revision  int64     `json:"revision"`
	CreatedAt string    `json:"created_at"`
	UpdatedAt string    `json:"updated_at"`
	Progress  *Progress `json:"progress,omitempty"`
}
type JobHistoryEntry struct {
	Revision  int64    `json:"revision"`
	ActorID   string   `json:"actor_id"`
	State     JobState `json:"state"`
	CreatedAt string   `json:"created_at"`
}
type InboxItem struct {
	ID                string          `json:"id"`
	ConversationID    string          `json:"conversation_id"`
	SenderWorkerID    string          `json:"sender_worker_id"`
	RecipientWorkerID string          `json:"recipient_worker_id"`
	Preview           string          `json:"preview"`
	PreviewTruncated  bool            `json:"preview_truncated"`
	Seen              bool            `json:"seen"`
	Acknowledged      bool            `json:"acknowledged"`
	CreatedAt         string          `json:"created_at"`
	OriginKind        string          `json:"origin_kind,omitempty"`
	HistoricalImport  bool            `json:"historical_import,omitempty"`
	Attention         *InboxAttention `json:"attention,omitempty"`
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
	OriginKind        string `json:"origin_kind,omitempty"`
	HistoricalImport  bool   `json:"historical_import,omitempty"`
	ID                string `json:"id"`
	ConversationID    string `json:"conversation_id"`
	SenderWorkerID    string `json:"sender_worker_id"`
	RecipientWorkerID string `json:"recipient_worker_id"`
	ReplyToMessageID  string `json:"reply_to_message_id,omitempty"`
	Body              string `json:"body"`
	CreatedAt         string `json:"created_at"`
}
type ConversationPage struct {
	ConversationID string    `json:"conversation_id"`
	RootMessageID  string    `json:"root_message_id"`
	Items          []Message `json:"items"`
	Cursor         string    `json:"cursor"`
	HasMore        bool      `json:"has_more"`
}
