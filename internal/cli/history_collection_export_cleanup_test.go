package cli

import (
	"errors"
	"os"
	"testing"

	"github.com/FireController-FireDevOps/FireController/internal/client"
)

func TestHistoryExportCleanupDiagnostic(t *testing.T) {
	if err := historyExportCleanupError(nil, true); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name      string
		removeErr error
		published bool
		code      string
	}{
		{"failed export", errors.New("synthetic removal error"), false, "export_cleanup_unconfirmed"},
		{"missing staging name", os.ErrNotExist, false, "export_cleanup_unconfirmed"},
		{"published export", errors.New("synthetic removal error"), true, "export_uncertain"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := historyExportCleanupError(tc.removeErr, tc.published)
			var diagnostic *client.Error
			if !errors.As(err, &diagnostic) || diagnostic.Code != tc.code {
				t.Fatalf("diagnostic = %v, want %s", err, tc.code)
			}
			if errors.Is(err, tc.removeErr) {
				t.Fatal("cleanup diagnostic exposes the underlying filesystem error")
			}
		})
	}
}
