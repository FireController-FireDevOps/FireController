package reviewruntime

import "testing"

func TestHostedOriginalCheckObservationAfterPublicationWindow(t *testing.T) {
	for _, tt := range []struct {
		reason string
		check  int64
		want   bool
	}{
		{"publication_not_proven", 0, true},
		{"attribution_window_closed", 42, true},
		{"attribution_window_closed", 0, false},
		{"invalid_actionable_count", 42, false},
	} {
		if got := mayObserveOriginalHostedCheck(tt.reason, tt.check); got != tt.want {
			t.Errorf("%s with check %d: observation permitted = %v, want %v", tt.reason, tt.check, got, tt.want)
		}
	}
}
