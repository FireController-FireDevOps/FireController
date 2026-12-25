package reviewexec

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/FireController-FireDevOps/FireController/internal/core"
)

func TestEffectivePolicyHTTPUnconfiguredProjection(t *testing.T) {
	const project = "project_exact"
	const effective = "?view=effective_round_defaults"
	missing := core.Fail("reviews_policy_unconfigured", "No explicitly configured policy.", http.StatusConflict)
	unavailable := core.Fail("storage_unavailable", "Policy storage unavailable.", http.StatusServiceUnavailable)
	denied := core.Fail("forbidden", "Read denied.", http.StatusForbidden)
	configured := EffectivePolicyRecord{
		PolicyRecord:           PolicyRecord{ProjectID: project, Revision: 7},
		EffectiveRoundDefaults: EffectiveRoundDefaults{Mode: "legacy"},
	}
	configuredJSON, err := json.Marshal(configured)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, query, wantRead, wantCode, wantBody string
		authError, readError                      error
		wantStatus                                int
	}{
		{name: "effective missing", query: effective, wantRead: "effective", readError: missing, wantStatus: http.StatusOK, wantBody: `{"project_id":"project_exact","state":"unconfigured"}`},
		{name: "ordinary missing stays conflict", wantRead: "ordinary", readError: missing, wantStatus: http.StatusConflict, wantCode: "reviews_policy_unconfigured"},
		{name: "authorization denial precedes read", query: effective, authError: denied, readError: missing, wantStatus: http.StatusForbidden, wantCode: "forbidden"},
		{name: "effective storage failure stays error", query: effective, wantRead: "effective", readError: unavailable, wantStatus: http.StatusServiceUnavailable, wantCode: "storage_unavailable"},
		{name: "effective unrelated conflict stays error", query: effective, wantRead: "effective", readError: core.Fail("other_conflict", "Other conflict.", http.StatusConflict), wantStatus: http.StatusConflict, wantCode: "other_conflict"},
		{name: "effective configured shape unchanged", query: effective, wantRead: "effective", wantStatus: http.StatusOK, wantBody: string(configuredJSON)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			writer := httptest.NewRecorder()
			request := httptest.NewRequest(http.MethodGet, "/reviews/policy"+tc.query, nil)
			request.Header.Set("X-Request-ID", "request_inert")
			var called string
			var authorized bool
			read := func(scope core.Scope, mode string) {
				if !authorized || scope.ProjectID != project || called != "" {
					t.Fatalf("read without exact authorized project scope")
				}
				called = mode
			}
			servePolicyRead(writer, request,
				func(got *http.Request, permission string) (core.Scope, error) {
					if got != request || permission != "read" || authorized {
						t.Fatalf("authorization changed")
					}
					authorized = true
					return core.Scope{ProjectID: project}, tc.authError
				},
				func(_ context.Context, scope core.Scope) (PolicyRecord, error) {
					read(scope, "ordinary")
					return configured.PolicyRecord, tc.readError
				},
				func(_ context.Context, scope core.Scope) (EffectivePolicyRecord, error) {
					read(scope, "effective")
					return configured, tc.readError
				},
			)
			if !authorized || called != tc.wantRead || writer.Code != tc.wantStatus {
				t.Fatalf("unexpected policy response: authorized=%t read=%q status=%d", authorized, called, writer.Code)
			}
			if tc.wantBody != "" && strings.TrimSpace(writer.Body.String()) != tc.wantBody {
				t.Fatalf("unexpected policy body: %s", writer.Body.String())
			}
			if tc.wantCode != "" {
				var envelope struct {
					Error core.Error `json:"error"`
				}
				if err := json.Unmarshal(writer.Body.Bytes(), &envelope); err != nil || envelope.Error.Code != tc.wantCode {
					t.Fatalf("unexpected error envelope: %s", writer.Body.String())
				}
			}
		})
	}
}
