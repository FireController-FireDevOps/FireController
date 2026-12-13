//go:build freebsd

package instancehealth

import (
	"syscall"
	"testing"
)

func TestAvailableDiskBytesOnFreeBSD(t *testing.T) {
	for _, tc := range []struct {
		available int64
		want      uint64
	}{{-1, 0}, {0, 0}, {3, 12288}} {
		stats := syscall.Statfs_t{Bavail: tc.available, Bsize: 4096}
		if got := availableDiskBytes(&stats); got != tc.want {
			t.Errorf("available blocks %d: got %d bytes, want %d", tc.available, got, tc.want)
		}
	}
}
