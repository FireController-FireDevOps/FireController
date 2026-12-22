package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/FireController-FireDevOps/FireController/internal/clientupdate"
)

func TestClientsUpdateFailureReportsSelection(t *testing.T) {
	revision := strings.Repeat("b", 40)
	for _, tc := range []struct {
		name            string
		result          clientupdate.Result
		message, action string
	}{
		{"before selection", clientupdate.Result{}, "The clients were not updated: fixture failure.", "The clients selected before are still in place unless the message says otherwise."},
		{"after selection", clientupdate.Result{State: "updated", SourceRevision: revision, PreviousRevision: strings.Repeat("a", 40)}, "Client revision " + revision + " was selected, but the update did not finish: fixture failure.", "Run clients status to inspect the selected release and wake helper before retrying."},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var stderr bytes.Buffer
			if code := reportClientsUpdate(context.Background(), &stderr, tc.result, errors.New("fixture failure")); code != ExitConfig {
				t.Fatal(code)
			}
			var got struct {
				Error diagnostic `json:"error"`
			}
			if err := json.Unmarshal(stderr.Bytes(), &got); err != nil {
				t.Fatal(err)
			}
			if got.Error.Code != "client_update_failed" || got.Error.Message != tc.message || got.Error.Action != tc.action {
				t.Fatalf("unexpected report: %+v", got.Error)
			}
		})
	}
}
