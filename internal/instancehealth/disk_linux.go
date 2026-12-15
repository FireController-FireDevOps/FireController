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
	return linuxDiskBytes(&s)
}

func linuxDiskBytes(s *syscall.Statfs_t) (uint64, uint64, error) {
	// Linux counts blocks in fragment-size units. Bsize is the preferred
	// transfer size, used as the kernel fallback when Frsize is zero.
	size := s.Frsize
	if size == 0 {
		size = s.Bsize
	}
	if size <= 0 {
		return 0, 0, syscall.EINVAL
	}
	unit := uint64(size)
	available, blocks := uint64(s.Bavail), uint64(s.Blocks)
	if available > math.MaxUint64/unit || blocks > math.MaxUint64/unit {
		return 0, 0, syscall.EOVERFLOW
	}
	return available * unit, blocks * unit, nil
}
