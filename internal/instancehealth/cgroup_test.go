package instancehealth

import (
	"strings"
	"testing"
)

func TestResolveCgroupV2DaemonLayouts(t *testing.T) {
	for _, fixture := range []struct {
		name, membership, mounts, want string
	}{
		{"systemd service", "0::/system.slice/fcd.service\n",
			"30 22 0:27 / /sys/fs/cgroup rw - cgroup2 cgroup rw\n",
			"/sys/fs/cgroup/system.slice/fcd.service"},
		{"valid mountpoint with non-ASCII space", "0::/system.slice/fcd.service\n",
			"30 22 0:27 / /run/cgroup\u00a0team rw - cgroup2 cgroup rw\n",
			"/run/cgroup\u00a0team/system.slice/fcd.service"},
		{"subtree mount", "0::/services/team/fcd\n",
			"30 22 0:27 /services/team /run/cgroup rw - cgroup2 cgroup rw\n",
			"/run/cgroup/fcd"},
		{"equivalent visible mounts", "0::/system.slice/fcd.service\n",
			"22 22 0:20 / / rw - ext4 root rw\n" +
				"30 22 0:27 / /sys/fs/cgroup rw - cgroup2 cgroup rw\n" +
				"31 22 0:27 / /run/cgroup rw - cgroup2 cgroup rw\n",
			"/run/cgroup/system.slice/fcd.service"},
		{"visible more specific mount", "0::/services/team/fcd\n",
			"22 22 0:20 / / rw - ext4 root rw\n" +
				"30 22 0:27 / /sys/fs/cgroup rw - cgroup2 cgroup rw\n" +
				"31 22 0:27 /services/team /run/cgroup rw - cgroup2 cgroup rw\n",
			"/run/cgroup/fcd"},
		{"reachable mount covering a sampled file", "0::/team/fcd\n",
			"22 22 0:20 / / rw - ext4 root rw\n" +
				"30 22 0:27 / /run/cgroup rw - cgroup2 cgroup rw\n" +
				"31 30 0:20 /fixture /run/cgroup/team/fcd/memory.current ro - ext4 root ro\n",
			""},
		{"old mount hidden under a stacked parent", "0::/team/fcd\n",
			"22 22 0:20 / / rw - ext4 root rw\n" +
				"28 22 0:24 / /run rw - tmpfs lower rw\n" +
				"29 28 0:24 /old /run/cgroup rw - tmpfs lower rw\n" +
				"30 28 0:25 / /run rw - tmpfs upper rw\n" +
				"31 30 0:27 / /run/cgroup rw - cgroup2 cgroup rw\n",
			"/run/cgroup/team/fcd"},
		{"container namespace root", "0::/\n",
			"30 22 0:27 / /sys/fs/cgroup ro - cgroup2 cgroup rw\n",
			"/sys/fs/cgroup"},
	} {
		t.Run(fixture.name, func(t *testing.T) {
			if got := resolveCgroupV2(fixture.membership, fixture.mounts, func(string) bool { return true }); got != fixture.want {
				t.Fatalf("daemon cgroup = %q, want %q", got, fixture.want)
			}
		})
	}
}

func TestResolveCgroupV2UsesReadableAliasWithoutChangingMountIdentity(t *testing.T) {
	const membership = "0::/team/fcd\n"
	const root = "22 22 0:20 / / rw - ext4 root rw\n"
	const first = "30 22 0:27 /team /private/cgroup rw - cgroup2 cgroup rw\n"
	const second = "31 22 0:27 /team /sys/fs/cgroup rw - cgroup2 cgroup rw\n"
	const broad = "32 22 0:27 / /run/cgroup rw - cgroup2 cgroup rw\n"
	const covered = "33 31 0:20 /fixture /sys/fs/cgroup/fcd/memory.stat ro - ext4 root ro\n"
	for _, tc := range []struct {
		name, mounts, want, denied string
	}{
		{"readable equivalent after denied limit", root + first + second + broad, "/sys/fs/cgroup/fcd", "memory.max"},
		{"readable equivalent after denied usage", root + first + second + broad, "/sys/fs/cgroup/fcd", "memory.current"},
		{"readable equivalent after denied statistics", root + first + second + broad, "/sys/fs/cgroup/fcd", "memory.stat"},
		{"no less specific fallback", root + first + broad, "", "memory.stat"},
		{"refuse visible overmount", root + first + second + broad + covered, "", "memory.stat"},
		{"keep ambiguous devices", root + first + strings.Replace(second, "0:27", "0:28", 1) + broad, "", "memory.stat"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			canOpen := func(filename string) bool {
				return filename != "/private/cgroup/fcd/"+tc.denied
			}
			if got := resolveCgroupV2(membership, tc.mounts, canOpen); got != tc.want {
				t.Fatalf("daemon cgroup = %q, want %q", got, tc.want)
			}
		})
	}
}
