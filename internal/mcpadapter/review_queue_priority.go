package mcpadapter

import (
	"encoding/json"
	"math"
	"slices"

	"github.com/FireController-FireDevOps/FireController/internal/client"
	"github.com/FireController-FireDevOps/FireController/internal/strictjson"
)

const (
	queuePriorityRead = "review_queue_priority_read"
	queuePrioritySet  = "review_queue_priority_set"
)

func queuePriorityArguments(name string, raw json.RawMessage) (arguments, error) {
	var args arguments
	if name == queuePriorityRead {
		var empty struct{}
		if strictjson.Decode(raw, &empty) != nil {
			return args, invalidArguments()
		}
		return args, nil
	}
	var wire struct {
		PullNumbers []int64 `json:"pull_numbers"`
		Priority    *bool   `json:"priority"`
		Revision    *int64  `json:"expected_revision"`
		Key         string  `json:"idempotency_key"`
	}
	if strictjson.Decode(raw, &wire) != nil || wire.Priority == nil || wire.Revision == nil || *wire.Revision < 0 ||
		len(wire.PullNumbers) == 0 || len(wire.PullNumbers) > 100 || !client.ValidMutationKey(wire.Key) {
		return args, invalidArguments()
	}
	// The service takes ascending numbers; callers may list them in any order.
	slices.Sort(wire.PullNumbers)
	for i, pull := range wire.PullNumbers {
		if pull < 1 || pull > math.MaxInt32 || i > 0 && pull == wire.PullNumbers[i-1] {
			return args, invalidArguments()
		}
	}
	args.key = wire.Key
	args.queuePriority = client.ReviewQueuePriorityChange{ExpectedRevision: *wire.Revision, PullNumbers: wire.PullNumbers, Priority: *wire.Priority}
	return args, nil
}

func queuePriorityDefinitions() []definition {
	object := func(properties map[string]any, required ...string) map[string]any {
		return map[string]any{"type": "object", "additionalProperties": false, "properties": properties, "required": append([]string{}, required...)}
	}
	return []definition{
		{queuePriorityRead, "Read every PR that carries the queue Priority mark, and the priority revision that review_queue_priority_set needs. No changes or provider work.", object(map[string]any{})},
		{queuePrioritySet, "Set (priority:true) or remove (priority:false) the queue Priority mark on the listed PRs in one write; other PRs keep theirs. Project writer, like the other queue changes. In Auto order a mark on any member moves its whole verified stack ahead, parents first; Manual order ignores marks. Setting needs PRs in the configured queue. Changes no saved position, round or running review, and requests none. Take expected_revision from review_queue_priority_read, not from review_execution_read.", object(map[string]any{
			"pull_numbers":      map[string]any{"type": "array", "minItems": 1, "maxItems": 100, "uniqueItems": true, "items": map[string]any{"type": "integer", "minimum": 1, "maximum": math.MaxInt32}},
			"priority":          map[string]any{"type": "boolean"},
			"expected_revision": map[string]any{"type": "integer", "minimum": 0, "description": "The current priority revision; 0 if no mark was ever set."},
			"idempotency_key":   map[string]any{"type": "string", "minLength": 1, "maxLength": 128, "pattern": "^[!-~]([ -~]{0,126}[!-~])?$", "description": "One to 128 printable ASCII bytes with no leading or trailing space. Retain the original key with the exact request after an unknown outcome."},
		}, "pull_numbers", "priority", "expected_revision", "idempotency_key")},
	}
}
