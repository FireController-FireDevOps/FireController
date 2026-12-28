package client

import (
	"context"
	"math"
	"net/http"
	"slices"
	"strings"
)

// JobQuestion is a question an agent asked the user on a job.
type JobQuestion struct {
	ID         string `json:"id"`
	JobID      string `json:"job_id"`
	WorkerID   string `json:"worker_id"`
	WorkerName string `json:"worker_name"`
	// UserName is who the question is with now. Empty is everyone on the project.
	UserName    string   `json:"user_name"`
	Question    string   `json:"question"`
	Detail      string   `json:"detail"`
	Options     []string `json:"options"`
	Recommended string   `json:"recommended"`
	// HeldStep is the step that waits. It is empty when the whole job waits.
	HeldStep       string `json:"held_step"`
	BlockerID      string `json:"blocker_id"`
	State          string `json:"state"`
	WithdrawReason string `json:"withdraw_reason"`
	Revision       int64  `json:"revision"`
	CreatedAt      string `json:"created_at"`
	UpdatedAt      string `json:"updated_at"`
	// Replies are the newest ones, oldest first: six, or three once settled.
	Replies []JobQuestionReply `json:"replies"`
	// EarlierReplies counts older replies this read leaves out.
	EarlierReplies int `json:"earlier_replies"`
}

type JobQuestionReply struct {
	Writer    string `json:"writer"`
	Name      string `json:"name"`
	Body      string `json:"body"`
	CreatedAt string `json:"created_at"`
	Delivered bool   `json:"delivered"`
	// UserID is the person who wrote it.
	UserID string `json:"user_id,omitempty"`
}

// AskJobQuestionRequest needs exactly one of HeldStep and WholeJob.
type AskJobQuestionRequest struct {
	Question    string   `json:"question"`
	Detail      string   `json:"detail,omitempty"`
	Options     []string `json:"options,omitempty"`
	Recommended string   `json:"recommended,omitempty"`
	HeldStep    string   `json:"held_step,omitempty"`
	WholeJob    bool     `json:"whole_job,omitempty"`
	// ForUser names one person, or "everyone". Empty is whoever asked for the
	// job, else everyone on the project.
	ForUser string `json:"for_user,omitempty"`
	// Files are IDs of pictures and pages already on the job that it is about.
	Files []string `json:"files,omitempty"`
}

// UpdateJobQuestionRequest settles, continues or moves a question. Action is
// accept, follow_up, withdraw or send_to. Following up and withdrawing need
// Text; send_to needs ForUser.
type UpdateJobQuestionRequest struct {
	ExpectedRevision int64  `json:"expected_revision"`
	Action           string `json:"action"`
	Text             string `json:"text,omitempty"`
	ForUser          string `json:"for_user,omitempty"`
}

type JobQuestionReceipt struct {
	ID       string `json:"id"`
	JobID    string `json:"job_id"`
	Revision int64  `json:"revision"`
	State    string `json:"state"`
	Outcome  string `json:"outcome"`
	// SentTo is only on a person's answer: the agent that got it.
	SentTo         string `json:"sent_to,omitempty"`
	SentToWorkerID string `json:"sent_to_worker_id,omitempty"`
}

// The service owns the exact limits and explains a refusal.
func ValidateAskJobQuestion(in AskJobQuestionRequest) error {
	if !checkpointText(in.Question, 1000, true) || !checkpointText(in.Detail, 4<<10, false) || !checkpointText(in.HeldStep, 500, false) ||
		(strings.TrimSpace(in.HeldStep) != "") == in.WholeJob || len(in.Options) == 1 || len(in.Options) > 4 || in.Recommended != "" && !slices.Contains(in.Options, in.Recommended) || !validPersonName(in.ForUser, false) || !validFileIDs(in.Files) {
		return mutationValidation()
	}
	for _, option := range in.Options {
		if !checkpointText(option, 300, true) {
			return mutationValidation()
		}
	}
	return nil
}

func ValidateUpdateJobQuestion(in UpdateJobQuestionRequest) error {
	needsText := in.Action == "follow_up" || in.Action == "withdraw"
	if in.ExpectedRevision < 1 || in.ExpectedRevision == math.MaxInt64 || !slices.Contains([]string{"accept", "follow_up", "withdraw", "send_to"}, in.Action) ||
		!checkpointText(in.Text, 4<<10, needsText) || !needsText && in.Text != "" ||
		!validPersonName(in.ForUser, in.Action == "send_to") || in.Action != "send_to" && in.ForUser != "" {
		return mutationValidation()
	}
	return nil
}

func (c *Client) AskJobQuestion(ctx context.Context, key, jobID string, in AskJobQuestionRequest) (JobQuestionReceipt, error) {
	if !validMutationKey(key) || !validID(jobID) || c.identity.WorkerID == "" {
		return JobQuestionReceipt{}, mutationValidation()
	}
	if err := ValidateAskJobQuestion(in); err != nil {
		return JobQuestionReceipt{}, err
	}
	var out JobQuestionReceipt
	if err := c.mutate(ctx, http.MethodPost, c.projectPath("jobs", jobID, "questions"), key, in, http.StatusCreated, &out); err != nil {
		return JobQuestionReceipt{}, err
	}
	if !validID(out.ID) || out.JobID != jobID || out.Revision != 1 || out.State != "open" {
		return JobQuestionReceipt{}, unknownMutation("invalid_response", "The service returned an invalid question receipt; its outcome is unknown.", http.StatusCreated)
	}
	return out, nil
}

func (c *Client) UpdateJobQuestion(ctx context.Context, key, jobID, questionID string, in UpdateJobQuestionRequest) (JobQuestionReceipt, error) {
	if !validMutationKey(key) || !validID(jobID) || !validID(questionID) || c.identity.WorkerID == "" {
		return JobQuestionReceipt{}, mutationValidation()
	}
	if err := ValidateUpdateJobQuestion(in); err != nil {
		return JobQuestionReceipt{}, err
	}
	var out JobQuestionReceipt
	if err := c.mutate(ctx, http.MethodPatch, c.projectPath("jobs", jobID, "questions", questionID), key, in, http.StatusOK, &out); err != nil {
		return JobQuestionReceipt{}, err
	}
	if out.ID != questionID || out.JobID != jobID || out.Revision != in.ExpectedRevision+1 || !validQuestionState(out.State) {
		return JobQuestionReceipt{}, unknownMutation("invalid_response", "The service returned an invalid question receipt; its outcome is unknown.", http.StatusOK)
	}
	return out, nil
}

func validQuestionState(state string) bool {
	return slices.Contains([]string{"open", "replied", "answered", "withdrawn"}, state)
}

// An older service sends no questions.
func validJobQuestions(job string, items []JobQuestion) bool {
	seen := map[string]bool{}
	for _, q := range items {
		if !validID(q.ID) || seen[q.ID] || q.JobID != job || q.WorkerID == "" || !validStoredChecklistWorker(q.WorkerID) || !validQuestionState(q.State) || q.Revision < 1 || q.Options == nil || q.Replies == nil ||
			!checkpointText(q.Question, 1000, true) || !checkpointText(q.Detail, 4<<10, false) || (q.HeldStep == "") == (q.BlockerID == "") || !validJobProgressTime(q.CreatedAt) || !validJobProgressTime(q.UpdatedAt) {
			return false
		}
		seen[q.ID] = true
		for _, reply := range q.Replies {
			if reply.Writer != "user" && reply.Writer != "worker" || !validJobProgressTime(reply.CreatedAt) {
				return false
			}
		}
	}
	return true
}
