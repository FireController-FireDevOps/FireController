package backuphealth

import (
	"strings"
	"testing"
)

func TestWindowsHealthDirectoryPath(t *testing.T) {
	tail := strings.Repeat(`folder\`, 44) + "reports"
	for _, tc := range []struct{ path, want string }{
		{`C:\reports`, `C:\reports`},
		{`C:\` + tail, `\\?\C:\` + tail},
		{`\\host\share\` + tail, `\\?\UNC\host\share\` + tail},
		{`\\?\C:\` + tail, `\\?\C:\` + tail},
		{`\\.\C:\` + tail, `\\.\C:\` + tail},
	} {
		if got := directoryPath(tc.path); got != tc.want {
			t.Errorf("directoryPath(%q) = %q, want %q", tc.path, got, tc.want)
		}
	}
}
