package client_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/FireController-FireDevOps/FireController/internal/client"
)

func TestCredentialLabelReceiptsConfirmSetClearAndUnchanged(t *testing.T) {
	for _, tc := range []struct{ action, label, outcome string }{
		{"set", "on-call", "labeled"},
		{"clear", "", "cleared"},
		{"already-labeled", "on-call", "unchanged"},
		{"already-cleared", "", "unchanged"},
	} {
		t.Run(tc.action, func(t *testing.T) {
			const credentialID = "credential-one"
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/api/v1/instance" {
					handshake(w)
					return
				}
				if r.Method != http.MethodPut || r.URL.Path != "/api/v1/projects/project-one/credentials/credential-one/label" {
					t.Errorf("unexpected label request %s %s", r.Method, r.URL.Path)
				}
				var body map[string]*string
				err := json.NewDecoder(r.Body).Decode(&body)
				label, present := body["label"]
				if err != nil || len(body) != 1 || !present || label == nil || *label != tc.label {
					t.Errorf("unexpected label body %+v, %v", body, err)
				}
				write(w, http.StatusOK, client.CredentialLabelReceipt{ID: credentialID, Outcome: tc.outcome, Label: tc.label})
			}))
			t.Cleanup(server.Close)
			c := newClient(t, server)
			got, err := c.LabelProjectCredential(t.Context(), "label-"+tc.action, credentialID, tc.label)
			if err != nil || got.ID != credentialID || got.Outcome != tc.outcome || got.Label != tc.label {
				t.Fatalf("got %+v, %v; want %s", got, err, tc.outcome)
			}
		})
	}
}
