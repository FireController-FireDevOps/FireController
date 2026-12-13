package client_test

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/benhook1013/FireController/internal/client"
)

func TestCredentialLabelReceiptsConfirmSetAndClear(t *testing.T) {
	for _, tc := range []struct{ action, label, outcome string }{
		{"set", "on-call", "labeled"},
		{"clear", "", "cleared"},
	} {
		t.Run(tc.action, func(t *testing.T) {
			const credentialID = "credential-one"
			c := historyClient(t, func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodPut || r.URL.Path != "/api/v1/projects/project-one/credentials/credential-one/label" {
					t.Errorf("unexpected label request %s %s", r.Method, r.URL.Path)
				}
				var body map[string]string
				if err := json.NewDecoder(r.Body).Decode(&body); err != nil || len(body) != 1 || body["label"] != tc.label {
					t.Errorf("unexpected label body %+v, %v", body, err)
				}
				write(w, http.StatusOK, client.CredentialLabelReceipt{ID: credentialID, Outcome: tc.outcome})
			})
			got, err := c.LabelProjectCredential(t.Context(), "label-"+tc.action, credentialID, tc.label)
			if err != nil || got.ID != credentialID || got.Outcome != tc.outcome {
				t.Fatalf("got %+v, %v; want %s", got, err, tc.outcome)
			}
		})
	}
}
