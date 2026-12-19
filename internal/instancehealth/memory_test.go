package instancehealth

import (
	"os"
	"path/filepath"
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
