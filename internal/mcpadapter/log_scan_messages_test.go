package mcpadapter

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/FireController-FireDevOps/FireController/internal/client"
)

// Refusals that sent agents round in circles in the first scan of their logs.
func TestRefusalsNameWhatWasWrong(t *testing.T) {
	for _, tc := range []struct{ name, patch, want string }{
		{"a CI blocker with text", `{"expected_revision":2,"add_blocker":{"kind":"ci","pull_number":224,"text":"why"}}`, "takes only pull_number"},
		{"a job blocker without its job", `{"expected_revision":2,"add_blocker":{"kind":"job","text":"why"}}`, "takes only job_id"},
		{"an unknown blocker", `{"expected_revision":2,"add_blocker":{"kind":"review"}}`, "Use kind job"},
		{"a blocker beside valid progress", `{"expected_revision":2,"progress":{"summary":"ok"},"add_blocker":{"kind":"person","text":"why"}}`, "takes worker_id and text"},
		{"add and clear together", `{"expected_revision":2,"add_blocker":{"kind":"ci","pull_number":2},"clear_blocker":{"id":"blocker_1"}}`, "not both"},
	} {
		var fields map[string]json.RawMessage
		if err := json.Unmarshal([]byte(tc.patch), &fields); err != nil {
			t.Fatal(err)
		}
		if _, err := client.DecodeJobPatch([]byte(tc.patch)); err == nil {
			t.Errorf("%s: accepted", tc.name)
		}
		if got := invalidJobUpdatePatch(fields); !strings.Contains(got.Message, tc.want) {
			t.Errorf("%s: %q", tc.name, got.Message)
		}
	}

	for status, want := range map[string]string{"consumed": "only with status dismissed", "dismissed": "needs a status_reason"} {
		reason := `,"status_reason":"done"`
		if status == "dismissed" {
			reason = ""
		}
		_, err := noteArguments("note_update", json.RawMessage(`{"idempotency_key":"note-key-0001","note_id":"note_1","expected_revision":1,"status":"`+status+`"`+reason+`}`))
		var d *Diagnostic
		if !errors.As(err, &d) || !strings.Contains(d.Message, want) {
			t.Errorf("%s: %v", status, err)
		}
	}

	schema := map[string]any{"type": "object", "additionalProperties": false, "properties": map[string]any{"size": map[string]any{"type": "string"}, "page": map[string]any{"type": "string"}}}
	var d *Diagnostic
	if err := explainInvalidArguments(invalidArguments(), schema, json.RawMessage(`{"page":"x","made_up":"y"}`)); !errors.As(err, &d) || !strings.Contains(d.Action, "takes only: page, size,") || strings.Contains(d.Action, "made_up") {
		t.Errorf("undeclared field: %v", d)
	}

	if got := workerChoice([]string{"worker_a", "worker_b"}); !strings.Contains(got, "worker_a, worker_b") {
		t.Error(got)
	}
	for given, want := range map[string]string{"job_read": "job_read", "mcp__codex_apps__firecontroller_job_read": "job_read", "mcp__claude_ai_FireController__job_read": "job_read", "mcp__x__batch": "batch", "firecontroller_job_read": "firecontroller_job_read"} {
		if got := batchToolName(given); got != want {
			t.Errorf("%s: %s", given, got)
		}
	}
}
