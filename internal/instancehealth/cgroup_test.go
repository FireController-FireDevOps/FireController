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
