package instancehealth

import (
	"bufio"
	"os"
	"path"
	"runtime"
	"slices"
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
	return resolveCgroupV2(string(membership), string(mounts), func(file string) bool {
		f, err := os.Open(file)
		if err != nil {
			return false
		}
		return f.Close() == nil
	})
}

var mountInfoUnescape = strings.NewReplacer(`\040`, " ", `\011`, "\t", `\012`, "\n", `\134`, "\\")

func cleanCgroupPath(value string) bool {
	return strings.HasPrefix(value, "/") && path.Clean(value) == value
}

var cgroupMemoryFiles = [...]string{"memory.max", "memory.current", "memory.stat"}

func resolveCgroupV2(membership, mounts string, canOpen func(string) bool) string {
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

	mountsByID := make(map[string]cgroupMount)
	scanner := bufio.NewScanner(strings.NewReader(mounts))
	for scanner.Scan() {
		fields := strings.Split(scanner.Text(), " ")
		if len(fields) < 10 {
			return ""
		}
		separator := 6
		for separator < len(fields) && fields[separator] != "-" {
			separator++
		}
		if separator+4 != len(fields) {
			return ""
		}
		point := mountInfoUnescape.Replace(fields[4])
		if !cleanCgroupPath(point) || mountsByID[fields[0]].id != "" || fields[0] == "" {
			return ""
		}
		mountsByID[fields[0]] = cgroupMount{
			id: fields[0], parent: fields[1], device: fields[2], point: point,
			root: mountInfoUnescape.Replace(fields[3]), unified: fields[separator+1] == "cgroup2",
		}
	}
	if scanner.Err() != nil {
		return ""
	}

	mountsByPath := make(map[mountPath]string, len(mountsByID))
	for _, mount := range mountsByID {
		parent := mount.parent
		if mountsByID[parent].id == "" || parent == mount.id && mount.point == "/" {
			// The parent of the namespace root may be outside the
			// process's root and absent from mountinfo.
			parent = ""
		}
		key := mountPath{parent: parent, point: mount.point}
		if _, exists := mountsByPath[key]; exists {
			mountsByPath[key] = "" // Ambiguous only if lookup reaches this edge.
		} else {
			mountsByPath[key] = mount.id
		}
	}
	bestRoot, device := "", ""
	var aliases []string
	ambiguous := false
	for _, mount := range mountsByID {
		if !mount.unified || !cleanCgroupPath(mount.root) || !withinCgroupPath(group, mount.root) {
			continue
		}
		relative := strings.TrimPrefix(strings.TrimPrefix(group, mount.root), "/")
		candidate := path.Join(mount.point, relative)
		if !visibleCgroupMount(candidate, mount.id, mountsByPath) {
			continue
		}
		switch {
		case len(mount.root) > len(bestRoot):
			bestRoot, device, ambiguous = mount.root, mount.device, false
			aliases = append(aliases[:0], candidate)
		case len(mount.root) == len(bestRoot):
			if mount.root != bestRoot || mount.device != device {
				ambiguous = true
			} else {
				aliases = append(aliases, candidate)
			}
		}
	}
	if ambiguous {
		return ""
	}
	// Accessibility chooses only among equivalent visible aliases. It
	// cannot disambiguate different devices or admit a less specific root.
	slices.Sort(aliases)
alias:
	for _, dir := range aliases {
		for _, file := range cgroupMemoryFiles {
			if !canOpen(path.Join(dir, file)) {
				continue alias
			}
		}
		return dir
	}
	return ""
}

type cgroupMount struct {
	id, parent, device, point, root string
	unified                         bool
}

func withinCgroupPath(child, parent string) bool {
	return parent == "/" || child == parent || strings.HasPrefix(child, parent+"/")
}

type mountPath struct{ parent, point string }

func visibleCgroupMount(dir, want string, mounts map[mountPath]string) bool {
	// Walk pathname prefixes the way mount lookup does. A child of a
	// covered lower mount is unreachable even if mountinfo still lists it.
	cross := func(mount, point string) (string, bool) {
		for range len(mounts) + 1 {
			next, ok := mounts[mountPath{parent: mount, point: point}]
			if !ok {
				return mount, true
			}
			if next == "" {
				return "", false
			}
			mount = next
		}
		return "", false
	}
	current, ok := cross("", "/")
	if !ok {
		return false
	}
	point := "/"
	if dir != "/" {
		for part := range strings.SplitSeq(strings.TrimPrefix(dir, "/"), "/") {
			point = path.Join(point, part)
			current, ok = cross(current, point)
			if !ok {
				return false
			}
		}
	}
	if current != want {
		return false
	}
	for _, file := range cgroupMemoryFiles {
		if mount, ok := cross(current, path.Join(dir, file)); !ok || mount != current {
			return false
		}
	}
	return true
}
