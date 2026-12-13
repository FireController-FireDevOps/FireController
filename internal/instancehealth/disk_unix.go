//go:build aix || darwin || dragonfly || freebsd

package instancehealth

import "syscall"

// diskSpace returns bytes available to the service and the volume size.
func diskSpace(path string) (uint64, uint64, error) {
	var s syscall.Statfs_t
	if err := syscall.Statfs(path, &s); err != nil {
		return 0, 0, err
	}
	return availableDiskBytes(&s), uint64(s.Blocks) * uint64(s.Bsize), nil
}

// FreeBSD can report a negative available count when its reserved blocks
// are in use. Clamp before converting to the unsigned API representation.
func availableDiskBytes(s *syscall.Statfs_t) uint64 {
	if s.Bavail <= 0 {
		return 0
	}
	return uint64(s.Bavail) * uint64(s.Bsize)
}
