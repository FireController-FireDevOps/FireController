package instancehealth

import "testing"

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
			if got := resolveCgroupV2(fixture.membership, fixture.mounts); got != fixture.want {
				t.Fatalf("daemon cgroup = %q, want %q", got, fixture.want)
			}
		})
	}
}
