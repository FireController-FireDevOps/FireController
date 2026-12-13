package instancehealth

import (
	"bufio"
	"os"
	"path"
	"runtime"
	"strings"
)

// daemonCgroupDir resolves only the daemon's own unified cgroup.
func daemonCgroupDir() string {
	if runtime.GOOS != "linux" {
		return ""
	}
	membership, err := os.ReadFile("/proc/self/cgroup")
	if err != nil {
		return ""
	}
	mounts, err := os.ReadFile("/proc/self/mountinfo")
	if err != nil {
		return ""
	}
	return resolveCgroupV2(string(membership), string(mounts))
}

var mountInfoUnescape = strings.NewReplacer(`\040`, " ", `\011`, "\t", `\012`, "\n", `\134`, "\\")

func cleanCgroupPath(value string) bool {
	return strings.HasPrefix(value, "/") && path.Clean(value) == value
}

func resolveCgroupV2(membership, mounts string) string {
	group := ""
	for _, line := range strings.Split(membership, "\n") {
		if !strings.HasPrefix(line, "0::") {
			continue
		}
		value := strings.TrimPrefix(line, "0::")
		if group != "" || !cleanCgroupPath(value) {
			return ""
		}
		group = value
	}
	if group == "" {
		return ""
	}

	dir, bestRoot := "", 0
	ambiguous := false
	scanner := bufio.NewScanner(strings.NewReader(mounts))
	for scanner.Scan() {
		fields := strings.Split(scanner.Text(), " ")
		if len(fields) < 10 {
			continue
		}
		separator := 6
		for separator < len(fields) && fields[separator] != "-" {
			separator++
		}
		if separator+3 >= len(fields) || fields[separator+1] != "cgroup2" {
			continue
		}
		root := mountInfoUnescape.Replace(fields[3])
		point := mountInfoUnescape.Replace(fields[4])
		if !cleanCgroupPath(root) || !cleanCgroupPath(point) {
			continue
		}
		var relative string
		switch {
		case group == root:
		case root == "/":
			relative = strings.TrimPrefix(group, "/")
		case strings.HasPrefix(group, root+"/"):
			relative = strings.TrimPrefix(group, root+"/")
		default:
			continue
		}
		candidate := path.Join(point, relative)
		switch {
		case len(root) > bestRoot:
			dir, bestRoot, ambiguous = candidate, len(root), false
		case len(root) == bestRoot && dir != candidate:
			ambiguous = true
		}
	}
	if scanner.Err() != nil || ambiguous {
		return ""
	}
	return dir
}
