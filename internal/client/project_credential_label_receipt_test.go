package client

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/FireController-FireDevOps/FireController/internal/profile"
)

func TestCredentialLabelUnknownReceiptPreservesOriginalRequest(t *testing.T) {
	const id = "credential_fixture"
	const key = "label-original"
	for _, tc := range []struct {
		name, label, body, media, code string
		status                         int
	}{
		{"wrong ID", "", `{"id":"credential_different","outcome":"cleared"}`, "application/json", "invalid_response", 200},
		{"unsupported outcome", "", `{"id":"credential_fixture","outcome":"unknown"}`, "application/json", "invalid_response", 200},
		{"transient reply failure", "", "unavailable", "text/plain", "service_unavailable", 503},
		{"clear receipt for set", "Fixture label", `{"id":"credential_fixture","outcome":"cleared"}`, "application/json", "invalid_response", 200},
		{"set receipt for clear", "", `{"id":"credential_fixture","outcome":"labeled","label":"Fixture label"}`, "application/json", "invalid_response", 200},
	} {
		t.Run(tc.name, func(t *testing.T) {
			base := &url.URL{Scheme: "https", Host: "synthetic.invalid"}
			c := &Client{base: base, token: "inert-transport-marker", identity: profile.Context{ProjectID: "project_fixture"}}
			want := CredentialLabelReceipt{ID: id, Outcome: "cleared"}
			if tc.label != "" {
				want.Outcome, want.Label = "labeled", tc.label
			}
			calls := 0
			c.http = &http.Client{Transport: identityBootstrapTransport(func(r *http.Request) (*http.Response, error) {
				if r.Method != http.MethodPut || r.URL.Path != "/api/v1/projects/project_fixture/credentials/"+id+"/label" || r.Header.Get("Idempotency-Key") != key {
					t.Error("credential label changed the original request target or key")
				}
				var payload map[string]*string
				err := json.NewDecoder(r.Body).Decode(&payload)
				label, present := payload["label"]
				if err != nil || len(payload) != 1 || !present || label == nil || *label != tc.label {
					t.Error("credential label changed the synthetic metadata request")
				}
				calls++
				status, media, body := tc.status, tc.media, tc.body
				if calls > 1 {
					wire, e := json.Marshal(want)
					if e != nil {
						return nil, e
					}
					status, media, body = 200, "application/json", string(wire)
				}
				return &http.Response{StatusCode: status, Header: http.Header{"Content-Type": []string{media}}, Body: io.NopCloser(strings.NewReader(body))}, nil
			})}
			receipt, err := c.LabelProjectCredential(t.Context(), key, id, tc.label)
			var failure *Error
			if !errors.As(err, &failure) || failure.Code != tc.code || !failure.OutcomeUnknown || calls != 1 || receipt != (CredentialLabelReceipt{}) {
				t.Fatal("unknown outcome was treated as success or retried automatically", receipt, err, calls)
			}
			receipt, err = c.LabelProjectCredential(t.Context(), key, id, tc.label)
			if err != nil || receipt != want || calls != 2 {
				t.Fatal("caller could not recover the exact request with its original key", receipt, err, calls)
			}
		})
	}
}
