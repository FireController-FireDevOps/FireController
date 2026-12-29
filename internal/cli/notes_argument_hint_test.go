package cli

import (
	"reflect"
	"testing"

	"github.com/FireController-FireDevOps/FireController/internal/client"
)

func TestNoteArgumentErrorUsesCLIFlags(t *testing.T) {
	const bodyAction = "Provide a valid body within the byte limit; for note_update, omit body when unchanged. No request was sent."
	const addAction = "Provide valid text with --body or --body-file within the byte limit. No request was sent."
	const updateAction = "Provide valid text with --body or --body-file within the byte limit. For notes update, omit both flags when unchanged. No request was sent."
	for _, tc := range []struct {
		name, operation, field, message, action, wantMessage, wantAction string
	}{
		{"add", "add", "body", "body must be nonblank valid UTF-8 text.", bodyAction, "--body or --body-file must be nonblank valid UTF-8 text.", addAction},
		{"update", "update", "body", "body exceeds 16384 decoded UTF-8 bytes (16 KiB).", bodyAction, "--body or --body-file exceeds 16384 decoded UTF-8 bytes (16 KiB).", updateAction},
		{"reason unchanged", "update", "status_reason", "status_reason is required.", "Provide status_reason for note_update. No request was sent.", "--reason is required.", "Provide --reason for notes update. No request was sent."},
	} {
		t.Run(tc.name, func(t *testing.T) {
			n := &noteInvocation{operation: tc.operation}
			details := map[string]any{"field": tc.field}
			failure := &client.Error{Code: "validation_failed", Message: tc.message, Action: tc.action, Details: details}
			got, ok := noteArgumentError(n, failure)
			if ok || got != n || got.argumentDiagnostic == nil {
				t.Fatal("changed diagnostic classification")
			}
			d := got.argumentDiagnostic
			if d.Code != "invalid_arguments" || d.Message != tc.wantMessage || d.Action != tc.wantAction || !reflect.DeepEqual(d.Details, details) {
				t.Fatalf("diagnostic = %#v", d)
			}
		})
	}
}
