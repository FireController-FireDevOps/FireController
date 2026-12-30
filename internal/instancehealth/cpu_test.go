package instancehealth

import (
	"os"
	"path/filepath"
	"testing"
	"time"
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

// The 21 Dec 2026 outage ran at about 1.8 of 2 cores; it must open after two
// high checks and clear only after two low ones.
func TestCPUWarningNeedsSustainedSaturation(t *testing.T) {
	var m Monitor
	at := time.Date(2026, 12, 21, 11, 0, 0, 0, time.UTC)
	var usage uint64
	step := func(name string, cores float64, used time.Duration, available, ok, keep, problem bool) {
		t.Helper()
		at = at.Add(Tick)
		usage += uint64(used.Microseconds())
		f := m.cpuEstimate(at, cores, usage, available)
		if f.ok != ok || f.keep["cpu"] != keep || (len(f.problems) == 1) != problem {
			t.Fatalf("%s: unexpected cpu finding: %+v", name, f)
		}
		if problem && f.problems[0].escalate != time.Hour {
			t.Fatal("a long overload must reach the phone")
		}
	}
	busy, idle := 9*Tick/5, Tick/4 // 1.8 and 0.25 cores
	step("baseline only", 2, 0, true, false, true, false)
	step("first high", 2, busy, true, true, true, false)
	step("second high opens", 2, busy, true, true, false, true)
	step("third high stays open", 2, busy, true, true, false, true)
	step("first low keeps", 2, idle, true, true, true, false)
	step("high resets recovery", 2, busy, true, true, true, false)
	step("second high opens again", 2, busy, true, true, false, true)
	step("unavailable resets baseline", 0, 0, false, false, false, false)
	step("new baseline keeps", 2, 0, true, false, true, false)
	step("first low keeps", 2, idle, true, true, true, false)
	step("second low clears", 2, idle, true, true, false, false)
	usage = 0
	step("counter reset is a new baseline", 2, 0, true, false, true, false)
}

func TestOverloadRefusalsNeedTwoBusyChecks(t *testing.T) {
	var m Monitor
	var total uint64
	step := func(name string, refused uint64, ok, keep, problem bool) {
		t.Helper()
		total += refused
		f := m.refusedEstimate(total)
		if f.ok != ok || f.keep["requests"] != keep || (len(f.problems) == 1) != problem {
			t.Fatalf("%s: unexpected refusal finding: %+v", name, f)
		}
		if problem && f.problems[0].escalate != time.Hour {
			t.Fatal("a long overload must reach the phone")
		}
	}
	step("baseline only", 50, false, true, false)
	step("first busy", 10, true, true, false)
	step("second busy opens", 12, true, false, true)
	step("first quiet keeps", 3, true, true, false)
	step("second quiet clears", 0, true, false, false)
}

// A CPU reading that is unavailable must not resolve an open request issue,
// and the reverse.
func TestOverloadResolvesOnlyObservedSubjects(t *testing.T) {
	m := Monitor{config: Config{CgroupDir: t.TempDir()}}
	f := m.overload(time.Now())
	if f.resolveOnly["cpu"] || f.kind != "overload" {
		t.Fatalf("unavailable cpu may resolve: %+v", f)
	}
	f = m.overload(time.Now())
	if f.resolveOnly["cpu"] || !f.resolveOnly["requests"] || !f.ok {
		t.Fatalf("requests must resolve on their own: %+v", f)
	}
}

func TestRefusedWebhooksOpenAtOnceAndClearAfterAnHour(t *testing.T) {
	var total uint64
	m := Monitor{config: Config{CgroupDir: t.TempDir(), RefusedWebhooks: func() uint64 { return total }}}
	opened := func(f finding) bool {
		for _, p := range f.problems {
			if p.subject == "webhooks" {
				if p.severity != "warning" || p.escalate != 0 {
					t.Fatalf("refused webhooks must stay a warning: %+v", p)
				}
				return true
			}
		}
		return false
	}
	total = 1
	if f := m.overload(time.Now()); !opened(f) || !f.resolveOnly["webhooks"] {
		t.Fatalf("a refusal before the first check must open: %+v", f)
	}
	for i := 1; i < webhookClearTicks; i++ {
		if f := m.overload(time.Now()); opened(f) || !f.keep["webhooks"] {
			t.Fatalf("quiet check %d must keep the issue: %+v", i, f)
		}
	}
	if f := m.overload(time.Now()); opened(f) || f.keep["webhooks"] {
		t.Fatalf("an hour without refusals must clear: %+v", f)
	}
}
