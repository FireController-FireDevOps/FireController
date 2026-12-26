package client

import (
	"strings"
	"testing"
)

func TestJobFinishRefusalsSayWhatToDoNext(t *testing.T) {
	c := &Client{token: "private-token-sentinel", credentialFile: "/private/credential"}
	for code, next := range map[string]string{
		"approved_work_left":        "don't empty the field just to get the check through",
		"check_required":            "ask a chat that didn't build it",
		"result_required":           "records result first",
		"check_off_reason_required": "check_off_reason",
		"done_when_required":        "Write done_when",
		"check_not_needed":          "set needs_check first",
		"job_checked":               "reopen the job",
		"closing_incomplete":        "send the same job_update through the batch tool",
		"change_size_required":      "Add size to what_changed",
		"change_body_required":      "what_changed.body",
		"change_listed":             "withdraw them first",
		"job_closed":                "reopen it first",
		"job_dropped":               "reopen the job",
		"replacement_not_found":     "the job that takes over",
		"question_unsettled":        "job_question_update",
	} {
		e, ok := c.serviceError([]byte(`{"error":{"code":"`+code+`","message":"SERVER_TEXT"},"request_id":"request-finish"}`), 409)
		if !ok || e.Code != code || !strings.Contains(e.Action, next) || strings.Contains(e.Message+e.Action, "SERVER_TEXT") || strings.Contains(e.Action, "Check the selected instance") {
			t.Errorf("%s: %+v %v", code, e, ok)
		}
	}
}
