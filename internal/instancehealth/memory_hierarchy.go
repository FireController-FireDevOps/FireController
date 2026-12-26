package instancehealth

import (
	"errors"
	"io"
	"os"
	"path"
	"strconv"
	"strings"
)

const defaultCgroupDir = "/sys/fs/cgroup"
const (
	maxCgroupMembershipBytes = 4096
	maxCgroupMountInfoBytes  = 1 << 20
	maxCgroupDepth           = 64
)

var (
	errUnlimitedCgroupMemory      = errors.New("unlimited cgroup memory")
	errMissingCgroupMax           = errors.New("missing cgroup memory limit")
	errCgroupHierarchyUnavailable = errors.New("unavailable cgroup memory hierarchy")
)

// visibleCgroupMemory samples the process cgroup and its ancestors through the
// visible unified mount. A parent's aggregate usage is measured against that
// parent's own limit, never against a child's usage or limit.
func visibleCgroupMemory(open func(string) (io.ReadCloser, error)) (uint64, uint64, error) {
	if open == nil {
		open = func(name string) (io.ReadCloser, error) { return os.Open(name) }
	}
	before, err := readCgroupMetadata(open, "/proc/self/cgroup", maxCgroupMembershipBytes)
	if err != nil {
		return 0, 0, err
	}
	dir, ok := visibleCgroupPath(before)
	if !ok {
		return 0, 0, errCgroupHierarchyUnavailable
	}
	mounts, err := readCgroupMetadata(open, "/proc/self/mountinfo", maxCgroupMountInfoBytes)
	if err != nil || !unifiedCgroupMount(mounts, dir) {
		return 0, 0, errCgroupHierarchyUnavailable
	}

	var used, limit uint64
	for at := dir; ; at = path.Dir(at) {
		u, l, err := cgroupMemoryWithOpen(at, open)
		switch {
		case errors.Is(err, errUnlimitedCgroupMemory):
			// Unbounded child groups still inherit their parents' limits.
		case at == defaultCgroupDir && errors.Is(err, errMissingCgroupMax):
			// The true hierarchy root has no memory.max interface.
		case err != nil:
			return 0, 0, err
		case l == 0:
			return 0, 0, errCgroupHierarchyUnavailable
		case limit == 0 || float64(u)/float64(l) > float64(used)/float64(limit):
			used, limit = u, l
		}
		if at == defaultCgroupDir {
			break
		}
	}
	after, err := readCgroupMetadata(open, "/proc/self/cgroup", maxCgroupMembershipBytes)
	if err != nil || after != before {
		return 0, 0, errIncoherentCgroupMemory
	}
	if limit == 0 {
		return 0, 0, errUnlimitedCgroupMemory
	}
	return used, limit, nil
}

func readCgroupMetadata(open func(string) (io.ReadCloser, error), name string, limit int64) (string, error) {
	f, err := open(name)
	if errors.Is(err, os.ErrNotExist) {
		return "", os.ErrNotExist
	}
	if err != nil {
		return "", errCgroupHierarchyUnavailable
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil || int64(len(data)) > limit {
		return "", errCgroupHierarchyUnavailable
	}
	return string(data), nil
}

func visibleCgroupPath(membership string) (string, bool) {
	var group string
	for line := range strings.SplitSeq(membership, "\n") {
		value, ok := strings.CutPrefix(line, "0::")
		if !ok {
			continue
		}
		if group != "" || !path.IsAbs(value) || path.Clean(value) != value ||
			strings.ContainsAny(value, "\\\r\x00") || strings.Count(value, "/") > maxCgroupDepth {
			return "", false
		}
		group = value
	}
	if group == "" {
		return "", false
	}
	return path.Join(defaultCgroupDir, group), true
}

var cgroupMountPathUnescape = strings.NewReplacer(`\040`, " ", `\011`, "\t", `\012`, "\n", `\134`, `\`)

// The supported mount uses the namespace's visible root and has no intervening
// mounts along the process path. An ambiguous mapping is not a low sample.
func unifiedCgroupMount(mountinfo, dir string) bool {
	seen := false
	for line := range strings.SplitSeq(mountinfo, "\n") {
		left, right, ok := strings.Cut(line, " - ")
		if !ok {
			continue
		}
		fields, fs := strings.Fields(left), strings.Fields(right)
		if len(fields) < 6 || len(fs) < 1 {
			continue
		}
		mount := cgroupMountPathUnescape.Replace(fields[4])
		if mount == defaultCgroupDir {
			if seen || fields[3] != "/" || fs[0] != "cgroup2" {
				return false
			}
			seen = true
		} else if strings.HasPrefix(mount, defaultCgroupDir+"/") &&
			(dir == mount || strings.HasPrefix(dir, mount+"/")) {
			return false
		}
	}
	return seen
}

// A hierarchy read uses the same stable limit, working set and dirty-page
// checks as a direct read. Only a missing root limit may be skipped.
func cgroupMemoryWithOpen(dir string, open func(string) (io.ReadCloser, error)) (uint64, uint64, error) {
	read := func(name string) (string, error) {
		value, err := readCgroupMetadata(open, path.Join(dir, name), 64)
		return strings.TrimSpace(value), err
	}
	maximum, err := read("memory.max")
	if errors.Is(err, os.ErrNotExist) {
		return 0, 0, errMissingCgroupMax
	}
	if err != nil {
		return 0, 0, err
	}
	if maximum == "max" {
		return 0, 0, errUnlimitedCgroupMemory
	}
	return cgroupMemoryAtLimit(maximum, func() (string, error) { return read("memory.max") }, func() (uint64, error) {
		return stableCgroupWorkingSet(func() (uint64, error) {
			value, err := read("memory.current")
			if err != nil {
				return 0, err
			}
			return strconv.ParseUint(value, 10, 64)
		}, func() (uint64, error) {
			stat, err := open(path.Join(dir, "memory.stat"))
			if err != nil {
				return 0, err
			}
			defer stat.Close()
			return cleanFileCache(stat)
		})
	})
}

var errIncoherentCgroupMemory = errors.New("incoherent cgroup memory sample")
