package instancehealth

import (
	"math"
	"syscall"
	"testing"
)

func TestLinuxDiskBytesUsesAccountingUnits(t *testing.T) {
	for _, tc := range []struct {
		name        string
		stats       syscall.Statfs_t
		free, total uint64
	}{
		{"fragment size", syscall.Statfs_t{Frsize: 512, Bsize: 4096, Bavail: 3, Blocks: 20}, 1536, 10240},
		{"equal sizes", syscall.Statfs_t{Frsize: 4096, Bsize: 4096, Bavail: 3, Blocks: 20}, 12288, 81920},
		{"zero fragment fallback", syscall.Statfs_t{Bsize: 4096, Bavail: 3, Blocks: 20}, 12288, 81920},
		{"full volume", syscall.Statfs_t{Frsize: 512, Bsize: 4096, Blocks: 20}, 0, 10240},
	} {
		t.Run(tc.name, func(t *testing.T) {
			free, total, err := linuxDiskBytes(&tc.stats)
			if err != nil || free != tc.free || total != tc.total {
				t.Errorf("got (%d, %d, %v), want (%d, %d, nil)", free, total, err, tc.free, tc.total)
			}
		})
	}
}

func TestLinuxDiskBytesRejectsInvalidAccounting(t *testing.T) {
	for _, tc := range []struct {
		name  string
		stats syscall.Statfs_t
		want  error
	}{
		{"no accounting unit", syscall.Statfs_t{Blocks: 20}, syscall.EINVAL},
		{"unrepresentable volume bytes", syscall.Statfs_t{Bsize: 2, Blocks: math.MaxUint64/2 + 1}, syscall.EOVERFLOW},
	} {
		t.Run(tc.name, func(t *testing.T) {
			free, total, err := linuxDiskBytes(&tc.stats)
			if free != 0 || total != 0 || err != tc.want {
				t.Fatalf("got (%d, %d, %v), want (0, 0, %v)", free, total, err, tc.want)
			}
		})
	}
}
