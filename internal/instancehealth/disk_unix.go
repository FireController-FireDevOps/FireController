//go:build aix || darwin || dragonfly || freebsd

package instancehealth

import (
	"math"
	"syscall"
)

// diskSpace returns bytes available to the service and the volume size.
func diskSpace(path string) (uint64, uint64, error) {
	var s syscall.Statfs_t
	if err := syscall.Statfs(path, &s); err != nil {
		return 0, 0, err
	}
	return unixDiskBytes(&s)
}

func unixDiskBytes(s *syscall.Statfs_t) (uint64, uint64, error) {
	if s.Bsize <= 0 {
		return 0, 0, syscall.EINVAL
	}
	unit, blocks := uint64(s.Bsize), uint64(s.Blocks)
	var available uint64
	// FreeBSD can report a negative available count when its reserved
	// blocks are in use. Clamp before converting to unsigned bytes.
	if s.Bavail > 0 {
		available = uint64(s.Bavail)
	}
	if blocks > math.MaxUint64/unit || available > math.MaxUint64/unit {
		return 0, 0, syscall.EOVERFLOW
	}
	return available * unit, blocks * unit, nil
}
