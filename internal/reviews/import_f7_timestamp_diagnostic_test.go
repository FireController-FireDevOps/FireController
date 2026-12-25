package reviews

import (
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/FireController-FireDevOps/FireController/internal/core"
)

func TestFreshObservationSingleDigitHourDiagnostic(t *testing.T) {
	const generic = "observed_at must be a valid RFC3339Nano timestamp no more than five minutes in the future."
	for _, tc := range []struct{ name, stamp, suggestion string }{
		{"UTC", "2026-01-02T9:15:00Z", "2026-01-02T09:15:00Z"},
		{"preserve offset and precision", "2026-01-02T3:04:05.120+05:30", "2026-01-02T03:04:05.120+05:30"},
		{"comma fraction unchanged", "2026-01-02T3:04:05,120Z", ""},
		{"unreal date unchanged", "2026-02-30T9:15:00Z", ""},
		{"wide offset unchanged", "2026-01-02T9:15:00+24:01", ""},
		{"future limit unchanged", "2999-01-02T9:15:00Z", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, normalize := range []func(*ObservationRequest) ([]byte, error){normalizeFullImport, normalizeFullObservation} {
				req := fullImportRequest()
				req.ObservedAt = tc.stamp
				body, err := normalize(&req)
				var failure *core.Error
				if body != nil || !errors.As(err, &failure) || failure.Status != http.StatusBadRequest ||
					failure.Code != "validation_failed" || req.ObservedAt != tc.stamp {
					t.Fatalf("expected strict validation rejection with original timestamp unchanged, got %v", err)
				}
				if tc.suggestion != "" {
					if !strings.Contains(failure.Message, "resend observed_at as "+tc.suggestion) {
						t.Fatalf("missing exact canonical suggestion: %v", failure)
					}
					req = fullImportRequest()
					req.ObservedAt = tc.suggestion
					if body, err := normalize(&req); err != nil || len(body) == 0 {
						t.Fatalf("the suggested spelling should pass existing strict normalization: %v", err)
					}
				} else if failure.Message != generic {
					t.Fatalf("unrelated invalid timestamp changed diagnostic: %s", failure.Message)
				}
			}
		})
	}
}
