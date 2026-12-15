//go:build freebsd

package instancehealth

import (
	"syscall"
	"testing"
)

func TestUnixDiskBytesOnFreeBSD(t *testing.T) {
	for _, tc := range []struct {
		available int64
		want      uint64
	}{{-1, 0}, {0, 0}, {3, 12288}} {
		stats := syscall.Statfs_t{Blocks: 5, Bavail: tc.available, Bsize: 4096}
		if got, total, err := unixDiskBytes(&stats); err != nil || got != tc.want || total != 20480 {
			t.Errorf("available blocks %d: got %d,%d,%v, want %d,20480,nil", tc.available, got, total, err, tc.want)
		}
	}
}

func TestUnixDiskBytesRejectsUnrepresentableCounts(t *testing.T) {
	for _, stats := range []syscall.Statfs_t{
		{Blocks: 1 << 52, Bavail: 1, Bsize: 4096},
		{Blocks: 1, Bavail: 1 << 52, Bsize: 4096},
	} {
		if available, total, err := unixDiskBytes(&stats); err != syscall.EOVERFLOW || available != 0 || total != 0 {
			t.Errorf("unrepresentable sample: got %d,%d,%v", available, total, err)
		}
	}
}
