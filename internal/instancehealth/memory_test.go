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
		{"file 1450\n", 1587},
		{"file 1450\nshmem unavailable\n", 1587},
	} {
		dir := t.TempDir()
		for name, value := range map[string]string{"memory.max": "1610", "memory.current": "1587", "memory.stat": c.stat} {
			if err := os.WriteFile(filepath.Join(dir, name), []byte(value), 0600); err != nil {
				t.Fatal(err)
			}
		}
		used, limit, err := cgroupMemoryWithOpen(dir, nil)
		if err != nil || used != c.want || limit != 1610 {
			t.Fatal(c.stat, used, limit, err)
		}
	}
}

// A keep result retains a previously open warning without creating a new one.
func TestMemoryWarningRequiresConsecutiveLowEstimates(t *testing.T) {
	var m Monitor
	limits := thresholds{memoryWarn: memoryWarnPercent}
	step := func(name string, used, limit uint64, available, ok, keep, problem bool) {
		t.Helper()
		f := m.memoryEstimate(limits, used, limit, available)
		if f.ok != ok || f.keep[""] != keep || (len(f.problems) == 1) != problem {
			t.Fatalf("%s: unexpected memory finding: %+v", name, f)
		}
	}
	step("first high", 90, 100, true, true, true, false)
	step("second high", 90, 100, true, true, true, false)
	step("third high opens", 90, 100, true, true, false, true)
	step("first low keeps", 85, 100, true, true, true, false)
	step("high resets recovery", 90, 100, true, true, true, false)
	step("first low after high keeps", 85, 100, true, true, true, false)
	step("unavailable resets recovery", 0, 0, false, false, false, false)
	step("first low after unavailable keeps", 85, 100, true, true, true, false)
	step("second low clears", 85, 100, true, true, false, false)
	step("continued low stays clear", 85, 100, true, true, false, false)
}

func TestMemorySampleCoherence(t *testing.T) {
	for _, tt := range []struct {
		name              string
		current, later    string
		stat              string
		ok, keep, problem bool
		high, low         int
	}{
		{"stable low", "95", "95", "file 15\nshmem 5\n", true, false, false, 0, 2},
		{"growth stays high", "95", "115", "file 25\nshmem 5\n", true, false, true, 4, 0},
		{"small growth still clears", "95", "96", "file 17\nshmem 5\n", true, false, false, 0, 2},
		{"decrease does not hide high", "98", "94", "file 15\nshmem 5\n", true, false, true, 4, 0},
		{"incoherent cache", "95", "", "file 101\nshmem 5\n", false, false, false, 3, 1},
		{"missing bracket", "95", "", "file 15\nshmem 5\n", false, false, false, 3, 1},
		{"invalid bracket", "95", "invalid", "file 15\nshmem 5\n", false, false, false, 3, 1},
		{"ordinary read failure", "", "", "file 15\nshmem 5\n", false, false, false, 3, 0},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var reads []string
			var currentReads int
			m := Monitor{memoryHigh: 3, memoryLow: 1}
			m.openCgroupFile = func(path string) (io.ReadCloser, error) {
				var data string
				name := filepath.Base(path)
				reads = append(reads, name)
				switch name {
				case "memory.max":
					data = "100"
				case "memory.current":
					currentReads++
					data = tt.current
					if currentReads > 1 {
						data = tt.later
					}
					if data == "" {
						return nil, os.ErrNotExist
					}
				case "memory.stat":
					data = tt.stat
				default:
					t.Fatalf("unexpected read: %s", path)
				}
				return io.NopCloser(strings.NewReader(data)), nil
			}
			f := m.memory(thresholds{memoryWarn: memoryWarnPercent})
			wantReads := "memory.max,memory.current,memory.stat,memory.current"
			if tt.ok {
				wantReads += ",memory.max"
			}
			if tt.name == "incoherent cache" {
				wantReads = "memory.max,memory.current,memory.stat"
			}
			if tt.current == "" {
				wantReads = "memory.max,memory.current"
			}
			if strings.Join(reads, ",") != wantReads || f.ok != tt.ok || f.keep[""] != tt.keep || (len(f.problems) == 1) != tt.problem || m.memoryHigh != tt.high || m.memoryLow != tt.low {
				t.Fatalf("got reads=%v finding=%+v high=%d low=%d", reads, f, m.memoryHigh, m.memoryLow)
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
				leaf + "/memory.max": tc.leafMax, leaf + "/memory.current": "95",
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

func TestMemoryWarningUsesVisibleAncestorWithoutClearingOnPartialSample(t *testing.T) {
	const parent = defaultCgroupDir + "/service"
	const leaf = parent + "/worker"
	files := map[string]string{
		"/proc/self/cgroup":        "0::/service/worker\n",
		"/proc/self/mountinfo":     "35 29 0:32 / " + defaultCgroupDir + " rw - cgroup2 cgroup rw\n",
		leaf + "/memory.max":       "max",
		parent + "/memory.max":     "1000",
		parent + "/memory.current": "900",
	}
	m := Monitor{config: Config{CgroupDir: defaultCgroupDir}}
	m.openCgroupFile = func(name string) (io.ReadCloser, error) {
		raw, ok := files[filepath.ToSlash(name)]
		if !ok {
			return nil, os.ErrNotExist
		}
		return io.NopCloser(strings.NewReader(raw)), nil
	}
	limits := thresholds{memoryWarn: memoryWarnPercent}
	for i := 1; i <= memoryWarnTicks; i++ {
		f := m.memory(limits)
		if !f.ok || (len(f.problems) == 1) != (i == memoryWarnTicks) {
			t.Fatalf("tick %d did not respect the ancestor warning streak: %+v", i, f)
		}
	}
	files[parent+"/memory.current"] = "800"
	if f := m.memory(limits); !f.ok || !f.keep[""] {
		t.Fatalf("first low should retain the warning: %+v", f)
	}
	delete(files, parent+"/memory.current")
	if f := m.memory(limits); f.ok {
		t.Fatalf("missing parent sample was evaluated: %+v", f)
	}
	files[parent+"/memory.current"] = "800"
	if f := m.memory(limits); !f.ok || !f.keep[""] {
		t.Fatalf("low after missing sample should still retain the warning: %+v", f)
	}
	if f := m.memory(limits); !f.ok || f.keep[""] {
		t.Fatalf("two available lows did not clear the warning: %+v", f)
	}
}

func TestCgroupMemoryRequiresStableLimitAndBoundsWorkingSetRetry(t *testing.T) {
	for _, tc := range []struct {
		name             string
		maxima, currents []string
		want             uint64
		ok               bool
	}{
		{"steady", []string{"1024", "1024"}, []string{"480", "480"}, 380, true},
		{"lowered", []string{"1024", "512"}, []string{"480", "480"}, 0, false},
		{"unlimited", []string{"1024", "max"}, []string{"480", "480"}, 0, false},
		{"fresh bracket", []string{"16384", "16384"}, []string{"100", "100000", "480", "480"}, 380, true},
		{"unstable twice", []string{"16384"}, []string{"100", "100000", "100", "100000"}, 0, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			maxima, currents := append([]string(nil), tc.maxima...), append([]string(nil), tc.currents...)
			open := func(name string) (io.ReadCloser, error) {
				var value string
				switch filepath.Base(name) {
				case "memory.max":
					if len(maxima) == 0 {
						t.Fatal("limit read exceeded bound")
					}
					value, maxima = maxima[0], maxima[1:]
				case "memory.current":
					if len(currents) == 0 {
						t.Fatal("usage read exceeded bound")
					}
					value, currents = currents[0], currents[1:]
				case "memory.stat":
					value = "file 100\nshmem 0\nfile_dirty 0\nfile_writeback 0\n"
				default:
					t.Fatalf("unexpected read %s", name)
				}
				return io.NopCloser(strings.NewReader(value)), nil
			}
			used, limit, err := cgroupMemoryWithOpen("/fixture", open)
			if (err == nil) != tc.ok || used != tc.want || (!tc.ok && limit != 0) || len(currents) != 0 || len(maxima) != 0 {
				t.Fatalf("used=%d limit=%d err=%v remaining=%v/%v", used, limit, err, maxima, currents)
			}
		})
	}
}
