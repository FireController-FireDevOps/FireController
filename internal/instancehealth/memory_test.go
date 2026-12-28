package instancehealth

import (
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Hot SQLite page cache is reclaimable and must not read as pressure
// (12 Dec 2026: 1308 of 1536 MiB working set, about 180 MiB anonymous).
func TestCgroupMemoryLeavesOutReclaimableFileCache(t *testing.T) {
	for _, c := range []struct {
		stat string
		want uint64
	}{
		{"anon 179\nfile 1305\nactive_file 1105\ninactive_file 200\nshmem 0\n", 282},
		{"anon 100\nfile 700\nshmem 300\n", 1187},
		{"anon 800\n", 1587},
		{"file 800\nshmem 40\nfile_dirty 600\nfile_writeback 140\n", 1567},
		{"file 800\nshmem 60\nfile_dirty 600\nfile_writeback 170\n", 1587},
		{"file 1587\nshmem 0\n", 0},
	} {
		dir := t.TempDir()
		for name, value := range map[string]string{"memory.max": "1610", "memory.current": "1587", "memory.stat": c.stat} {
			if err := os.WriteFile(filepath.Join(dir, name), []byte(value), 0600); err != nil {
				t.Fatal(err)
			}
		}
		used, limit, err := cgroupMemory(dir)
		if err != nil || used != c.want || limit != 1610 {
			t.Fatal(c.stat, used, limit, err)
		}
	}
}

func TestCgroupMemoryRejectsContradictoryStableCache(t *testing.T) {
	dir := t.TempDir()
	for name, value := range map[string]string{"memory.max": "1610", "memory.current": "1587", "memory.stat": "file 1588\nshmem 0\n"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(value), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if used, limit, err := cgroupMemory(dir); err == nil || used != 0 || limit != 0 {
		t.Fatalf("contradictory sample: used=%d limit=%d err=%v", used, limit, err)
	}
}

func TestCgroupMemoryWithUnavailableStatistics(t *testing.T) {
	dir := t.TempDir()
	for name, value := range map[string]string{"memory.max": "1610", "memory.current": "1587"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(value), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if _, _, err := cgroupMemory(dir); err == nil {
		t.Fatal("missing optional cgroup statistics presented as a complete memory sample")
	}
	if err := os.WriteFile(filepath.Join(dir, "memory.stat"), []byte("file 1305\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if used, limit, err := cgroupMemory(dir); err != nil || used != 282 || limit != 1610 {
		t.Fatal("available statistics did not restore usable sampling", used, limit, err)
	}
}

func TestMemoryStreakRestartsAfterUnlimitedSample(t *testing.T) {
	dir := t.TempDir()
	write := func(name, value string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte(value), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write("memory.max", "1610")
	write("memory.current", "1587")
	write("memory.stat", "anon 1587\n")
	m := &Monitor{config: Config{CgroupDir: dir}}
	for i := 1; i < memoryWarnTicks; i++ {
		if sample := m.memory(); !sample.ok || !sample.keep[""] || len(sample.problems) != 0 {
			t.Fatalf("high sample %d before streak: %+v", i, sample)
		}
	}
	write("memory.max", "max")
	if sample := m.memory(); sample.ok || m.memoryHigh != 0 {
		t.Fatalf("unlimited sample must be unevaluated and break the streak: %+v", sample)
	}
	write("memory.max", "1610")
	for i := 1; i <= memoryWarnTicks; i++ {
		sample := m.memory()
		if !sample.ok || (len(sample.problems) == 1) != (i == memoryWarnTicks) || sample.keep[""] != (i < memoryWarnTicks) {
			t.Fatalf("high sample %d of the new streak: %+v", i, sample)
		}
	}
}

func TestCgroupMemoryBracketsStatisticsAndBoundsRetry(t *testing.T) {
	page := uint64(os.Getpagesize())
	base := uint64(1 << 24)
	for _, tc := range []struct {
		name     string
		usage    []uint64
		want     uint64
		unstable bool
	}{
		{"stable", []uint64{1550, 1550}, 1400, false},
		{"small increase", []uint64{base, base + page}, base - 150, false},
		{"small decrease", []uint64{base + page, base}, base - 150, false},
		{"fresh pair after a change", []uint64{base, base + page + 1, base, base}, base - 150, false},
		{"inconclusive after both attempts", []uint64{base, base + page + 1, base + page + 1, base}, 0, true},
		{"contradictory cache during movement", []uint64{100, 101, 101, 100}, 0, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var reads, sample int
			got, err := stableCgroupWorkingSet(func() (uint64, error) {
				if reads == len(tc.usage) {
					t.Fatal("sampled usage beyond the attempt bound")
				}
				value := tc.usage[reads]
				reads++
				return value, nil
			}, func() (uint64, error) {
				sample++
				return 150, nil
			})
			if got != tc.want || (err != nil) != tc.unstable || reads != len(tc.usage) || sample != reads/2 {
				t.Fatalf("used=%d usage reads=%d stats reads=%d err=%v", got, reads, sample, err)
			}
		})
	}
}

func TestMemorySamplesCurrentCgroupAndPreservesExplicitOverride(t *testing.T) {
	first, second := t.TempDir(), t.TempDir()
	for _, dir := range []string{first, second} {
		for name, value := range map[string]string{"memory.max": "1610", "memory.current": "1587", "memory.stat": "anon 1587\n"} {
			if err := os.WriteFile(filepath.Join(dir, name), []byte(value), 0600); err != nil {
				t.Fatal(err)
			}
		}
	}
	m := &Monitor{}
	current, reads := first, 0
	resolve := func() string { reads++; return current }
	for range memoryWarnTicks - 1 {
		if got := m.memoryWithCgroup(resolve); !got.ok || len(got.problems) != 0 {
			t.Fatalf("first group warned early: %+v", got)
		}
	}
	current = second
	if got := m.memoryWithCgroup(resolve); !got.ok || len(got.problems) != 0 || m.memoryHigh != 1 || reads != memoryWarnTicks {
		t.Fatalf("new group inherited the previous group's streak: %+v, reads=%d", got, reads)
	}
	explicit := &Monitor{config: Config{CgroupDir: first}}
	if got := explicit.memoryWithCgroup(func() string {
		t.Fatal("an explicit cgroup override must not resolve process membership")
		return ""
	}); !got.ok || len(got.problems) != 0 {
		t.Fatalf("explicit override did not sample: %+v", got)
	}
}

func TestCgroupMemoryRequiresStableLimit(t *testing.T) {
	for _, tc := range []struct {
		name  string
		after string
		ok    bool
	}{
		{"steady", "1024", true},
		{"lowered", "512", false},
		{"unlimited", "max", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			maximum := "1024"
			reads := 0
			used, limit, err := cgroupMemoryWithinStableLimit(func() (string, error) {
				reads++
				return maximum, nil
			}, func() (uint64, error) {
				maximum = tc.after
				return 480, nil
			})
			if reads != 2 || (err == nil) != tc.ok || tc.ok && (used != 480 || limit != 1024) || !tc.ok && (used != 0 || limit != 0) {
				t.Fatalf("reads=%d used=%d limit=%d err=%v", reads, used, limit, err)
			}
		})
	}
}

func TestVisibleCgroupMemorySamplesEachFiniteGroup(t *testing.T) {
	const root = defaultCgroupDir
	const parent = root + "/service"
	const leaf = parent + "/worker"
	const mount = "35 29 0:32 / " + root + " rw - cgroup2 cgroup rw\n"
	for _, tc := range []struct {
		name                                    string
		leafMax, parentUsed, mounts, membership string
		wantUsed, wantLimit                     uint64
		wantErr, forbidMemoryRead               bool
	}{
		{name: "unlimited leaf has busy parent", leafMax: "max", parentUsed: "920", wantUsed: 900, wantLimit: 1000},
		{name: "finite leaf is tighter", leafMax: "100", parentUsed: "500", wantUsed: 95, wantLimit: 100},
		{name: "finite parent is tighter", leafMax: "1000", parentUsed: "920", wantUsed: 900, wantLimit: 1000},
		{name: "missing parent sample", leafMax: "100", wantErr: true},
		{name: "intervening mount refused", mounts: mount + "36 35 0:33 / " + parent + " rw - tmpfs tmpfs rw\n", wantErr: true, forbidMemoryRead: true},
		{name: "nonunified mount refused", mounts: "35 29 0:32 / " + root + " rw - tmpfs tmpfs rw\n", wantErr: true, forbidMemoryRead: true},
		{name: "outside membership refused", membership: "0::/../service\n", wantErr: true, forbidMemoryRead: true},
		{name: "ambiguous membership refused", membership: "0::/service\n0::/worker\n", wantErr: true, forbidMemoryRead: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			mounts, membership := tc.mounts, tc.membership
			if mounts == "" {
				mounts = mount
			}
			if membership == "" {
				membership = "0::/service/worker\n"
			}
			files := map[string]string{
				"/proc/self/cgroup": membership, "/proc/self/mountinfo": mounts,
				leaf + "/memory.max": tc.leafMax, leaf + "/memory.current": "95", leaf + "/memory.stat": "file 0\n",
				parent + "/memory.max": "1000", parent + "/memory.current": tc.parentUsed,
				parent + "/memory.stat": "file 30\nshmem 10\n",
			}
			open := func(name string) (io.ReadCloser, error) {
				name = filepath.ToSlash(name)
				if tc.forbidMemoryRead && strings.HasPrefix(name, root+"/") {
					t.Fatalf("unsupported layout read a memory interface: %s", name)
				}
				if !strings.HasPrefix(name, root+"/") && name != "/proc/self/cgroup" && name != "/proc/self/mountinfo" {
					t.Fatalf("walk left its cgroup mount: %s", name)
				}
				raw, ok := files[name]
				if !ok || raw == "" {
					return nil, os.ErrNotExist
				}
				return io.NopCloser(strings.NewReader(raw)), nil
			}
			used, limit, err := visibleCgroupMemory(open)
			if (err != nil) != tc.wantErr || used != tc.wantUsed || limit != tc.wantLimit {
				t.Fatalf("unexpected hierarchy observation used=%d limit=%d err=%v", used, limit, err)
			}
		})
	}
}
