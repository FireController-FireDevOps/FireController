package client

import (
	"context"
	"time"
)

// JobQuestionAnswer is one answer a person gave with what they were asked, or a
// question nobody has answered since it was last asked.
type JobQuestionAnswer struct {
	QuestionID string `json:"question_id"`
	JobID      string `json:"job_id"`
	JobTitle   string `json:"job_title"`
	JobStatus  string `json:"job_status"`
	WorkerID   string `json:"worker_id"`
	WorkerName string `json:"worker_name"`
	// State is the question's state now.
	State       string   `json:"state"`
	AskedAt     string   `json:"asked_at"`
	Question    string   `json:"question"`
	Detail      string   `json:"detail"`
	FollowUp    string   `json:"follow_up,omitempty"`
	FollowUpAt  string   `json:"follow_up_at,omitempty"`
	Options     []string `json:"options"`
	Recommended string   `json:"recommended"`
	// HeldStep is the step that waits. It is empty when the whole job waits.
	HeldStep string `json:"held_step"`
	// UserID and UserName are who answered, or who an unanswered question is
	// with. Empty is everyone on the project.
	UserID     string `json:"user_id"`
	UserName   string `json:"user_name"`
	Answer     string `json:"answer"`
	AnsweredAt string `json:"answered_at,omitempty"`
	// AsRecommended compares the exact texts; nil means nothing to compare.
	AsRecommended  *bool  `json:"as_recommended,omitempty"`
	WithdrawReason string `json:"withdraw_reason,omitempty"`
}

// JobQuestionsOptions selects questions. Person is who answered, by name or ID.
type JobQuestionsOptions struct {
	PageOptions
	Person, JobID, Since, State string
}

func ValidateJobQuestions(o JobQuestionsOptions) error {
	if _, err := pageQuery(o.PageOptions); err != nil || !validPersonName(o.Person, false) || o.JobID != "" && !validID(o.JobID) || o.State != "" && !validQuestionState(o.State) {
		return validation()
	}
	if o.Since != "" {
		if _, err := time.Parse(time.RFC3339Nano, o.Since); err != nil {
			return validation()
		}
	}
	return nil
}

// JobQuestions lists what people were asked and answered across the project,
// newest first, finished jobs included.
func (c *Client) JobQuestions(ctx context.Context, o JobQuestionsOptions) (Page[JobQuestionAnswer], error) {
	if err := ValidateJobQuestions(o); err != nil {
		return Page[JobQuestionAnswer]{}, err
	}
	if o.Limit == 0 {
		o.Limit = 20
	}
	query, err := pageQuery(o.PageOptions)
	if err != nil {
		return Page[JobQuestionAnswer]{}, err
	}
	for name, value := range map[string]string{"person": o.Person, "job_id": o.JobID, "since": o.Since, "state": o.State} {
		if value != "" {
			query.Set(name, value)
		}
	}
	var page Page[JobQuestionAnswer]
	if err := c.get(ctx, c.projectPath("job-questions"), query, true, &page); err != nil {
		return Page[JobQuestionAnswer]{}, err
	}
	if !validPage(page, o.PageOptions) {
		return Page[JobQuestionAnswer]{}, invalidResponse()
	}
	for _, v := range page.Items {
		if !validID(v.QuestionID) || !validID(v.JobID) || o.JobID != "" && v.JobID != o.JobID || !validQuestionState(v.State) || o.State != "" && v.State != o.State || v.Options == nil ||
			!validTimestamp(v.AskedAt) || v.AnsweredAt != "" && !validTimestamp(v.AnsweredAt) || (v.AsRecommended != nil) != (v.AnsweredAt != "" && v.Recommended != "") {
			return Page[JobQuestionAnswer]{}, invalidResponse()
		}
	}
	return page, nil
}
