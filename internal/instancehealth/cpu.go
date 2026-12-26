package instancehealth

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

var errUnlimitedCgroupCPU = errors.New("cgroup cpu is unlimited")

func cgroupCPUWithOpen(dir string, open func(string) (io.ReadCloser, error)) (float64, uint64, error) {
	if open == nil {
		open = func(path string) (io.ReadCloser, error) { return os.Open(path) }
	}
	read := func(name string) (string, error) {
		f, err := open(filepath.Join(dir, name))
		if err != nil {
			return "", err
		}
		defer f.Close()
		body, err := io.ReadAll(io.LimitReader(f, 4097))
		if err != nil || len(body) > 4096 {
			return "", errors.New("unavailable")
		}
		return string(body), nil
	}
	maximum, err := read("cpu.max")
	if err != nil {
		return 0, 0, err
	}
	fields := strings.Fields(maximum)
	if len(fields) != 2 {
		return 0, 0, errors.New("cpu.max is malformed")
	}
	if fields[0] == "max" {
		return 0, 0, errUnlimitedCgroupCPU
	}
	quota, err := strconv.ParseUint(fields[0], 10, 64)
	if err != nil {
		return 0, 0, err
	}
	period, err := strconv.ParseUint(fields[1], 10, 64)
	if err != nil || period == 0 || quota == 0 {
		return 0, 0, errors.New("cpu.max is malformed")
	}
	stat, err := read("cpu.stat")
	if err != nil {
		return 0, 0, err
	}
	for _, line := range strings.Split(stat, "\n") {
		if value, ok := strings.CutPrefix(line, "usage_usec "); ok {
			usage, err := strconv.ParseUint(strings.TrimSpace(value), 10, 64)
			if err != nil {
				return 0, 0, err
			}
			return float64(quota) / float64(period), usage, nil
		}
	}
	return 0, 0, errors.New("cpu.stat has no usage_usec")
}
