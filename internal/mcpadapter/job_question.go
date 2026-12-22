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
			client.AskJobQuestionRequest
		}
		if strictjson.Decode(data, &in) != nil || !validID(in.JobID) || !validKey(in.Key) || client.ValidateAskJobQuestion(in.AskJobQuestionRequest) != nil {
			return args, invalidArguments()
		}
		args.id, args.key, args.ask = in.JobID, in.Key, in.AskJobQuestionRequest
		return args, nil
	}
	var in struct {
		JobID      string `json:"job_id"`
		QuestionID string `json:"question_id"`
		Key        string `json:"idempotency_key"`
		client.UpdateJobQuestionRequest
	}
	if strictjson.Decode(data, &in) != nil || !validID(in.JobID) || !validID(in.QuestionID) || !validKey(in.Key) || client.ValidateUpdateJobQuestion(in.UpdateJobQuestionRequest) != nil {
		return args, invalidArguments()
	}
	args.id, args.itemID, args.key, args.question = in.JobID, in.QuestionID, in.Key, in.UpdateJobQuestionRequest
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
		{jobQuestionAskTool, "Ask the user a question on a job when only they can decide. It goes to their inbox on the website, and the answer comes back to the job's assignee as a message. Name the one step that waits in held_step and carry on with the rest; use whole_job only when nothing else can go on. Give two to four options with your recommendation when you can: picking one settles the question. Refused with no_project_user when the project has no user yet; send an inbox question instead.", schema(map[string]any{
			"job_id": id, "idempotency_key": id,
			"question":    text(1000, "One question in plain words that makes sense on its own."),
			"detail":      text(4<<10, "Optional background: what you found, links, what each option means."),
			"options":     map[string]any{"type": "array", "minItems": 2, "maxItems": 4, "items": map[string]any{"type": "string", "minLength": 1, "maxLength": 300}},
			"recommended": text(300, "The option you recommend, repeated exactly."),
			"held_step":   text(500, "The one step that waits for the answer. Do not take it until the question is settled."),
			"whole_job":   map[string]any{"type": "boolean", "description": "The whole job waits and shows as blocked. Use instead of held_step."},
		}, "job_id", "idempotency_key", "question")},
		{jobQuestionUpdateTool, "Settle or continue a question you asked the user. accept: a typed reply gives you what you need, so the wait ends. follow_up: ask again in text. withdraw: you no longer need it; give the reason in text. Questions and their revisions are in job_read.", schema(map[string]any{
			"job_id": id, "question_id": id, "idempotency_key": id,
			"expected_revision": map[string]any{"type": "integer", "minimum": 1, "maximum": int64(math.MaxInt64 - 1)},
			"action":            map[string]any{"type": "string", "enum": []string{"accept", "follow_up", "withdraw"}},
			"text":              text(4<<10, "The follow-up question or the reason for withdrawing. Omit for accept."),
		}, "job_id", "question_id", "idempotency_key", "expected_revision", "action")},
	}
}
