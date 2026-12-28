package mcpadapter

import (
	"context"
	"encoding/json"

	"github.com/FireController-FireDevOps/FireController/internal/client"
	"github.com/FireController-FireDevOps/FireController/internal/gitref"
	"github.com/FireController-FireDevOps/FireController/internal/strictjson"
	"github.com/FireController-FireDevOps/FireController/internal/workstylemodel"
)

const workStyleRead, workStyleSet = "work_style_read", "work_style_set"

type workStyleArguments struct {
	project, worker, key string
	request              workstylemodel.SetRequest
}

func parseWorkStyle(name string, raw json.RawMessage) (arguments, error) {
	if name == workStyleRead {
		var in struct {
			Branch        string `json:"branch,omitempty"`
			TargetProject string `json:"target_project,omitempty"`
		}
		if strictjson.Decode(raw, &in) != nil || in.Branch != "" && !gitref.ValidBranchName(in.Branch) || in.TargetProject != "" && !validID(in.TargetProject) {
			return arguments{}, invalidArguments()
		}
		return arguments{workStyle: workStyleArguments{project: in.TargetProject, request: workstylemodel.SetRequest{Branch: in.Branch}}}, nil
	}
	var in struct {
		Style          string             `json:"style"`
		Amount         string             `json:"amount,omitempty"`
		Branch         string             `json:"branch,omitempty"`
		Changes        map[string]*string `json:"changes,omitempty"`
		Basis          string             `json:"basis"`
		IdempotencyKey string             `json:"idempotency_key"`
		TargetProject  string             `json:"target_project,omitempty"`
		TargetWorker   string             `json:"target_worker,omitempty"`
	}
	if strictjson.Decode(raw, &in) != nil {
		return arguments{}, invalidArguments()
	}
	var changes map[string]string
	if in.Changes != nil {
		changes = make(map[string]string, len(in.Changes))
		for key, value := range in.Changes {
			if value == nil {
				return arguments{}, invalidArguments()
			}
			changes[key] = *value
		}
	}
	request := workstylemodel.SetRequest{Style: in.Style, Amount: in.Amount, Branch: in.Branch, Changes: changes, Basis: in.Basis}
	if !request.Valid() || !validKey(in.IdempotencyKey) || in.TargetProject != "" && !validID(in.TargetProject) ||
		in.TargetWorker != "" && (in.TargetProject == "" || !validID(in.TargetWorker)) {
		return arguments{}, invalidArguments()
	}
	return arguments{workStyle: workStyleArguments{project: in.TargetProject, worker: in.TargetWorker, key: in.IdempotencyKey, request: request}}, nil
}

func runWorkStyle(ctx context.Context, c *client.Client, name string, args workStyleArguments) (any, error) {
	if args.project != "" {
		var err error
		if c, err = c.ForProjectWorker(args.project, args.worker); err != nil {
			return nil, err
		}
	}
	if name == workStyleRead {
		return c.WorkStyle(ctx, args.request.Branch)
	}
	return c.SetWorkStyle(ctx, args.key, args.request)
}

func workStyleDefinitions() []definition {
	text := func(description string) map[string]any {
		return map[string]any{"type": "string", "minLength": 1, "maxLength": 128, "description": description}
	}
	branch := map[string]any{"type": "string", "minLength": 1, "maxLength": 200, "description": "Branch agents push to, for develop. A valid Git branch name of at most 200 UTF-8 bytes. Default: the project's own, or develop."}
	project := text("Optional: another project this credential manages.")
	return []definition{
		{workStyleRead, `Read the answers to "How do you want to work?": each way of working with its settings and AGENTS.md lines, the review amounts, the closest to the project's current settings, and the one its repository suggests. Changes nothing. Ask the user before saving one.`, map[string]any{"type": "object", "additionalProperties": false, "properties": map[string]any{
			"branch": branch, "target_project": project,
		}}},
		{workStyleSet, "Save the way of working the user picked: every setting it changes, or none. Needs project management permission. On a new project it also sets PR reviews up. Automatic reviews start in the acting worker's name.", map[string]any{"type": "object", "additionalProperties": false, "required": []string{"style", "basis", "idempotency_key"}, "properties": map[string]any{
			"style":           map[string]any{"type": "string", "enum": workstylemodel.StyleIDs()},
			"amount":          map[string]any{"type": "string", "enum": workstylemodel.AmountIDs(), "description": "How much review. Required except for jobs, which takes none."},
			"branch":          branch,
			"changes":         map[string]any{"type": "object", "additionalProperties": map[string]any{"type": "string"}, "description": "Values the user wants instead of the preset's, by setting key. An empty value clears it."},
			"basis":           text("basis from the read the user chose from."),
			"idempotency_key": text("Reuse this exact key and request after an unknown outcome."),
			"target_project":  project,
			"target_worker":   text("With target_project: that project's worker to start automatic reviews as."),
		}}},
	}
}
