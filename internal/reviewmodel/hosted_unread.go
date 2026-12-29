// Package reviewmodel defines review replies shared by the service and client.
package reviewmodel

// HostedUnreadComment is one raw provider comment of a finished Hosted review
// the parser could not read. Body is verbatim provider text, never parsed.
type HostedUnreadComment struct {
	Kind      string `json:"kind"`
	CommentID int64  `json:"comment_id"`
	ReviewID  int64  `json:"review_id,omitempty"`
	Path      string `json:"path,omitempty"`
	Line      int64  `json:"line,omitempty"`
	StartLine int64  `json:"start_line,omitempty"`
	CreatedAt string `json:"created_at"`
	UpdatedAt string `json:"updated_at,omitempty"`
	Body      string `json:"body"`
	Truncated bool   `json:"truncated,omitempty"`
}

// HostedUnreadComments shows a finished Hosted review that FireController
// could not read, with the provider's raw comments, so the review agent can
// record its findings by hand. It is a read projection: no provider work.
type HostedUnreadComments struct {
	Status          string                `json:"status"`
	AttemptID       string                `json:"attempt_id"`
	AttemptRevision int64                 `json:"attempt_revision"`
	OperationID     string                `json:"operation_id"`
	PullNumber      int64                 `json:"pull_number"`
	Round           int64                 `json:"round"`
	HeadSHA         string                `json:"head_sha"`
	Released        bool                  `json:"released"`
	ReleaseReason   string                `json:"release_reason,omitempty"`
	Comments        []HostedUnreadComment `json:"comments"`
	CommentsOmitted int64                 `json:"comments_omitted,omitempty"`
	NextAction      string                `json:"next_action"`
}
