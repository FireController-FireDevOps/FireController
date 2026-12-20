package offsite

import (
	"errors"
	"fmt"
	"strings"
	"syscall"
	"testing"

	"github.com/FireController-FireDevOps/FireController/internal/core"
)

func TestBatchArchiveLinkFailureReportsCrossFilesystemPlacement(t *testing.T) {
	const detail = "fixture provider-state diagnostic"
	for _, tc := range []struct {
		name      string
		cause     error
		placement bool
	}{
		{"cross-filesystem", syscall.EXDEV, true},
		{"other link error", syscall.EIO, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := batchArchiveLinkFailure(fmt.Errorf("%s: %w", detail, tc.cause))
			var diagnostic *core.Error
			if !errors.As(got, &diagnostic) || diagnostic.Status != 503 || diagnostic.Code != "offsite_storage_unavailable" {
				t.Fatalf("unexpected structured diagnostic: %v", got)
			}
			hasPlacement := strings.Contains(diagnostic.Message, "hard links") && strings.Contains(diagnostic.Message, "same filesystem")
			if hasPlacement != tc.placement || strings.Contains(diagnostic.Message, detail) {
				t.Fatalf("unexpected public diagnostic: %q", diagnostic.Message)
			}
		})
	}
}
