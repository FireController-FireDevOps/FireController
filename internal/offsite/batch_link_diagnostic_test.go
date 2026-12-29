package offsite

import (
	"errors"
	"fmt"
	"runtime"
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
		{"Windows ERROR_NOT_SAME_DEVICE or Unix EEXIST", syscall.Errno(17), runtime.GOOS == "windows"},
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

func TestBatchFailureKeepsActionableArchivePlacementGuidance(t *testing.T) {
	const retainedPrivateDetail = "private fixture config path"
	var failures batchDestinationFailures
	if err := failures.aggregate(); err != nil {
		t.Fatal(err)
	}
	if got := failures.record(batchArchiveLinkFailure(fmt.Errorf("%s: %w", retainedPrivateDetail, syscall.EIO))); got != "offsite_storage_unavailable" {
		t.Fatal(got)
	}
	wantGeneric := failure("offsite_batch_failed")
	if got := failures.aggregate(); got.Error() != wantGeneric.Error() {
		t.Fatalf("ordinary storage failure got placement guidance: %v", got)
	}
	if got := failures.record(batchArchiveLinkFailure(fmt.Errorf("%s: %w", retainedPrivateDetail, syscall.EXDEV))); got != "offsite_storage_unavailable" {
		t.Fatal(got)
	}
	if got := failures.record(errors.New(retainedPrivateDetail)); got != "offsite_failed" {
		t.Fatal(got)
	}
	var diagnostic *core.Error
	if got := failures.aggregate(); !errors.As(got, &diagnostic) || diagnostic.Code != "offsite_batch_failed" || diagnostic.Status != 503 ||
		!strings.Contains(diagnostic.Message, "same filesystem") || strings.Contains(diagnostic.Message, retainedPrivateDetail) {
		t.Fatalf("unexpected aggregate diagnostic: %v", got)
	}
}
