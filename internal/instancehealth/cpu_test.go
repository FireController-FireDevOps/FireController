package instancehealth

import (
	"os"
	"path/filepath"
	"testing"
)

func TestCgroupCPUReadsQuotaAndUsage(t *testing.T) {
	for _, c := range []struct {
		max, stat string
		cores     float64
		usage     uint64
		ok        bool
	}{
		{"200000 100000\n", "usage_usec 272404051\nuser_usec 216960203\n", 2, 272404051, true},
		{"50000 100000\n", "user_usec 1\nusage_usec 7\n", 0.5, 7, true},
		{"max 100000\n", "usage_usec 7\n", 0, 0, false},
		{"200000 100000\n", "user_usec 1\n", 0, 0, false},
		{"200000\n", "usage_usec 7\n", 0, 0, false},
	} {
		dir := t.TempDir()
		for name, value := range map[string]string{"cpu.max": c.max, "cpu.stat": c.stat} {
			if err := os.WriteFile(filepath.Join(dir, name), []byte(value), 0600); err != nil {
				t.Fatal(err)
			}
		}
		cores, usage, err := cgroupCPUWithOpen(dir, nil)
		if (err == nil) != c.ok || cores != c.cores || usage != c.usage {
			t.Fatal(c.max, c.stat, cores, usage, err)
		}
	}
	if _, _, err := cgroupCPUWithOpen(t.TempDir(), nil); err == nil {
		t.Fatal("missing cgroup files must not be an observation")
	}
}
