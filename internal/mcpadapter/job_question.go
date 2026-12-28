package mcpadapter

import (
	"encoding/json"
	"math"

	"github.com/FireController-FireDevOps/FireController/internal/client"
	"github.com/FireController-FireDevOps/FireController/internal/strictjson"
)

const (
	jobQuestionAskTool    = "job_question_ask"
	jobQuestionUpdateTool = "job_question_update"
)

func jobQuestionTool(name string) bool {
	return name == jobQuestionAskTool || name == jobQuestionUpdateTool
}

func jobQuestionArguments(name string, data json.RawMessage) (arguments, error) {
	var args arguments
	if name == jobQuestionAskTool {
		var in struct {
			JobID string `json:"job_id"`
			Key   string `json:"idempotency_key"`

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
		if strictjson.Decode(data, &in) != nil || !validID(in.JobID) || !validKey(in.Key) {
			return args, invalidArguments()
		}
		args.id, args.key, args.ask = in.JobID, in.Key, client.AskJobQuestionRequest{Question: in.Question, Detail: in.Detail, Options: in.Options, Recommended: in.Recommended, HeldStep: in.HeldStep, WholeJob: in.WholeJob, ForUser: in.ForUser, Files: in.Files}
		if err := client.ValidateAskJobQuestion(args.ask); err != nil {
			return arguments{}, invalidArguments()
		}
		return args, nil
	}
	var in struct {
		JobID      string `json:"job_id"`
		QuestionID string `json:"question_id"`
		Key        string `json:"idempotency_key"`

		ExpectedRevision int64  `json:"expected_revision"`
		Action           string `json:"action"`
		Text             string `json:"text,omitempty"`
		ForUser          string `json:"for_user,omitempty"`
	}
	if strictjson.Decode(data, &in) != nil || !validID(in.JobID) || !validID(in.QuestionID) || !validKey(in.Key) {
		return args, invalidArguments()
	}
	args.id, args.itemID, args.key, args.question = in.JobID, in.QuestionID, in.Key, client.UpdateJobQuestionRequest{ExpectedRevision: in.ExpectedRevision, Action: in.Action, Text: in.Text, ForUser: in.ForUser}
	if err := client.ValidateUpdateJobQuestion(args.question); err != nil {
		return arguments{}, invalidArguments()
	}
	return args, nil
}

func jobQuestionDefinitions() []definition {
	schema := func(properties map[string]any, required ...string) map[string]any {
		return map[string]any{"type": "object", "properties": properties, "required": required, "additionalProperties": false}
	}
	text := func(max int, description string) map[string]any {
		return map[string]any{"type": "string", "minLength": 1, "maxLength": max, "description": description}
	}
	id := map[string]any{"type": "string", "minLength": 1, "maxLength": 128}
	return []definition{
		{jobQuestionAskTool, "Ask the user a question on a job when only they can decide. It goes to the website inbox of whoever asked for the job, else of everyone on the project; the first person to answer keeps it. The answer comes back to the job's assignee as a message. Name the one step that waits in held_step and carry on with the rest; use whole_job only when nothing else can go on. Give two to four options with your recommendation when you can: picking one settles the question.", schema(map[string]any{
			"job_id": id, "idempotency_key": id,
			"question":    text(1000, "One question in plain words that makes sense on its own."),
			"detail":      text(4<<10, "Optional background: what you found, links, what each option means."),
			"options":     map[string]any{"type": "array", "minItems": 2, "maxItems": 4, "items": map[string]any{"type": "string", "minLength": 1, "maxLength": 300}},
			"recommended": text(300, "The option you recommend, repeated exactly."),
			"held_step":   text(500, "The one step that waits for the answer. Do not take it until the question is settled."),
			"for_user":    text(128, "Name the person when only they can decide: a name from people_list, or everyone. Omit it otherwise."),
			"files":       map[string]any{"type": "array", "minItems": 1, "maxItems": 12, "items": id, "description": "IDs from job_file_add of pictures or pages the question is about. They show with it."},
			"whole_job":   map[string]any{"type": "boolean", "description": "The whole job waits and shows as blocked. Use instead of held_step."},
		}, "job_id", "idempotency_key", "question")},
		{jobQuestionUpdateTool, "Settle, continue or move a question you asked the user. accept: a typed reply gives you what you need, so the wait ends. follow_up: ask again in text. withdraw: you no longer need it; give the reason in text. send_to: give the question to someone else, or everyone, in for_user. Questions and their revisions are in job_read.", schema(map[string]any{
			"job_id": id, "question_id": id, "idempotency_key": id,
			"expected_revision": map[string]any{"type": "integer", "minimum": 1, "maximum": int64(math.MaxInt64 - 1)},
			"action":            map[string]any{"type": "string", "enum": []string{"accept", "follow_up", "withdraw", "send_to"}},
			"text":              text(4<<10, "The follow-up question or the reason for withdrawing. Omit for accept and send_to."),
			"for_user":          text(128, "Only for send_to: a name from people_list, or everyone."),
		}, "job_id", "question_id", "idempotency_key", "expected_revision", "action")},
	}
}
