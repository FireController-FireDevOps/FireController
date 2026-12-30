package reviews

import (
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/FireController-FireDevOps/FireController/internal/core"
)

func TestObservationRunAndAttemptClockGuidance(t *testing.T) {
	for _, tc := range []struct {
		name     string
		validate func(string, string) error
	}{
		{"run", func(start, finish string) error {
			return validateRunTimes(RunInput{Outcome: "completed", StartedAt: start, FinishedAt: finish})
		}},
		{"attempt", func(start, finish string) error {
			return validateAttemptTimes(Attempt{State: "completed", StartedAt: start, FinishedAt: finish})
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const start, finish = "2026-01-02T03:04:05.1Z", "2026-01-02T03:04:06Z"
			if err := tc.validate(start, finish); err != nil {
				t.Fatalf("canonical timestamps refused: %v", err)
			}
			for _, times := range [][2]string{
				{"2026-01-02T3:04:05.1Z", finish},
				{"2026-01-02T03:04:05,1Z", finish},
				{finish, start},
			} {
				err := tc.validate(times[0], times[1])
				var failure *core.Error
				if !errors.As(err, &failure) || failure.Status != http.StatusBadRequest || failure.Code != "validation_failed" ||
					!strings.Contains(failure.Message, "ordered") || !strings.Contains(failure.Message, "canonical RFC3339Nano") ||
					!strings.Contains(failure.Message, "two-digit hours and a decimal point for fractional seconds") ||
					strings.Contains(failure.Message, times[0]) {
					t.Fatalf("unexpected %s clock diagnostic: %v", tc.name, err)
				}
			}
		})
	}
}
