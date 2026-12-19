//go:build packaged_smoke

package packagedsmoke

import (
	"encoding/json"
	"testing"
)

// Report a fixed diagnostic label, never arbitrary child stderr. The
// daemon can include persistence details, paths or private fixture values.
func sanitizedShutdownDiagnostic(data []byte, clipped bool) string {
	if clipped || len(data) > 4096 {
		return "bounded-output"
	}
	if len(data) == 0 {
		return "none"
	}
	var frame struct {
		Error struct {
			Code    string
			Message string
		}
	}
	if json.Unmarshal(data, &frame) != nil {
		return "unclassified"
	}
	if frame.Error.Code == "shutdown_failed" {
		switch frame.Error.Message {
		case "Native review workers did not settle within the shutdown budget; inspect retained evidence before restarting.":
			return "native-review-workers"
		case "The GitHub merge gate did not settle within the shutdown budget.":
			return "merge-gate"
		case "Database retention did not settle within the shutdown budget.":
			return "database-retention"
		case "The instance health monitor did not settle within the shutdown budget.":
			return "instance-health"
		case "History collection did not settle within the shutdown budget.":
			return "history-collection"
		case "The HTTP service required forced shutdown.":
			return "http-shutdown"
		case "The managed backup worker did not settle within the shutdown budget; inspect retained backup status before restarting.":
			return "managed-backup"
		default:
			return "other-shutdown-failure"
		}
	}
	switch frame.Error.Code {
	case "serve_failed":
		return "serve-failed"
	case "internal_error":
		return "internal-error"
	case "backup_worker_stopped":
		return "backup-worker-stopped"
	case "review_execution_stopped":
		return "review-supervisor-stopped"
	default:
		return "unclassified"
	}
}

func TestPackagedShutdownDiagnosticNeverEchoesCapturedData(t *testing.T) {
	for _, tc := range []struct {
		input   string
		clipped bool
		want    string
	}{
		{"", false, "none"},
		{`{"error":{"code":"shutdown_failed","message":"The HTTP service required forced shutdown.","details":{"path":"private-fixture-value"}}}`, false, "http-shutdown"},
		{`{"error":{"code":"shutdown_failed","message":"private-fixture-value"}}`, false, "other-shutdown-failure"},
		{`{"error":{"code":"private-fixture-value","message":"private-fixture-value"}}`, false, "unclassified"},
		{`{"error":{"code":"internal_error"}}`, false, "internal-error"},
		{`{"error":{"code":"internal_error"}}`, true, "bounded-output"},
		{`{"error":{"code":"internal_error"}} extra private-fixture-value`, false, "unclassified"},
		{"private-fixture-value", false, "unclassified"},
	} {
		if got := sanitizedShutdownDiagnostic([]byte(tc.input), tc.clipped); got != tc.want {
			t.Errorf("sanitized shutdown label %q, want %q", got, tc.want)
		}
	}
}
