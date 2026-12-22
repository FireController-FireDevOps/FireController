package instancehealth

import (
	"errors"
	"fmt"
	"github.com/FireController-FireDevOps/FireController/internal/core"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// Sustained CPU saturation starves the single SQLite writer before anything
// else fails: on 21 Dec 2026 a slow webhook query held the daemon at about
// 1.8 of its 2 cores for hours, writes timed out and the daemon stopped,
// while only memory, disk and backups had alerts.
const (
	cpuWarnPercent = 80
	cpuWarnTicks   = 2
	// An overload this long needs someone now, so it goes to the phone.
	overloadEscalate = time.Hour
	cpuClearTicks    = 2
	// Requests refused as overloaded in one check that count as a symptom.
	overloadWarnResponses = 10
)

var errUnlimitedCgroupCPU = errors.New("cgroup cpu is unlimited")

type cpuSample struct {
	at    time.Time
	usage uint64 // cumulative usage_usec
}

// overload reports sustained CPU saturation and requests that keep being
// refused as overloaded, the symptom users see as half-loaded pages.
func (m *Monitor) overload(now time.Time) finding {
	cores, usage, err := cgroupCPUWithOpen(m.config.CgroupDir, m.openCgroupFile)
	f := m.cpuEstimate(now, cores, usage, err == nil)
	refused := m.refusedEstimate(core.OverloadedResponses())
	f.problems = append(f.problems, refused.problems...)
	for subject := range refused.keep {
		f.keep[subject] = true
	}
	// Each half resolves only its own subject, and only when it observed.
	f.resolveOnly = map[string]bool{"cpu": f.ok, "requests": refused.ok}
	f.ok = f.ok || refused.ok
	return f
}

// refusedEstimate counts overloaded refusals since the previous check. The
// first check only sets the baseline.
func (m *Monitor) refusedEstimate(total uint64) finding {
	f := finding{kind: "overload", keep: map[string]bool{}}
	m.mu.Lock()
	defer m.mu.Unlock()
	last, seen := m.refusedLast, m.refusedSeen
	m.refusedLast, m.refusedSeen = total, true
	if !seen || total < last {
		f.keep["requests"] = true
		return f
	}
	f.ok = true
	refused := total - last
	if refused < overloadWarnResponses {
		m.refusedHigh = 0
		if m.refusedLow < cpuClearTicks {
			m.refusedLow++
		}
		if m.refusedLow < cpuClearTicks {
			f.keep["requests"] = true
		}
		return f
	}
	m.refusedLow = 0
	m.refusedHigh++
	if m.refusedHigh >= cpuWarnTicks {
		f.problems = append(f.problems, observation{kind: "overload", subject: "requests", severity: "warning", escalate: overloadEscalate, detail: fmt.Sprintf("%d requests were refused as overloaded since the last check, for %d checks; pages may load partly.", refused, m.refusedHigh)})
	} else {
		f.keep["requests"] = true
	}
	return f
}

// cpuEstimate compares the usage since the previous check with the quota.
// The first available sample only sets the baseline.
func (m *Monitor) cpuEstimate(now time.Time, cores float64, usage uint64, available bool) finding {
	f := finding{kind: "overload", keep: map[string]bool{}}
	m.mu.Lock()
	defer m.mu.Unlock()
	last := m.cpuLast
	if !available || cores <= 0 {
		m.cpuLast, m.cpuLow = cpuSample{}, 0
		return f
	}
	m.cpuLast = cpuSample{now, usage}
	elapsed := now.Sub(last.at)
	if last.at.IsZero() || elapsed <= 0 || usage < last.usage {
		// No interval to judge yet: keep what is open, change no streak.
		f.keep["cpu"] = true
		return f
	}
	f.ok = true
	percent := float64(usage-last.usage) / (float64(elapsed.Microseconds()) * cores) * 100
	if percent < cpuWarnPercent {
		m.cpuHigh = 0
		if m.cpuLow < cpuClearTicks {
			m.cpuLow++
		}
		if m.cpuLow < cpuClearTicks {
			f.keep["cpu"] = true
		}
		return f
	}
	m.cpuLow = 0
	m.cpuHigh++
	if m.cpuHigh >= cpuWarnTicks {
		f.problems = append(f.problems, observation{kind: "overload", subject: "cpu", severity: "warning", escalate: overloadEscalate, detail: fmt.Sprintf("CPU use is %.0f%% of a %.1f-core cgroup limit for %d checks; writes may be starved.", percent, cores, m.cpuHigh)})
	} else {
		f.keep["cpu"] = true
	}
	return f
}

// cgroupCPUWithOpen reads the cgroup v2 quota in cores and the cumulative
// usage in microseconds. An unlimited quota is not an observation.
func cgroupCPUWithOpen(dir string, open func(string) (io.ReadCloser, error)) (float64, uint64, error) {
	if open == nil {
		open = func(path string) (io.ReadCloser, error) { return os.Open(path) }
	}
	read := func(name string) (string, error) {
		f, err := open(filepath.Join(dir, name))
		if err != nil {
			return "", err
		}
		defer f.Close()
		body, err := io.ReadAll(io.LimitReader(f, 4097))
		if err != nil || len(body) > 4096 {
			return "", errors.New("unavailable")
		}
		return string(body), nil
	}
	maximum, err := read("cpu.max")
	if err != nil {
		return 0, 0, err
	}
	fields := strings.Fields(maximum)
	if len(fields) != 2 {
		return 0, 0, errors.New("cpu.max is malformed")
	}
	if fields[0] == "max" {
		return 0, 0, errUnlimitedCgroupCPU
	}
	quota, err := strconv.ParseUint(fields[0], 10, 64)
	if err != nil {
		return 0, 0, err
	}
	period, err := strconv.ParseUint(fields[1], 10, 64)
	if err != nil || period == 0 || quota == 0 {
		return 0, 0, errors.New("cpu.max is malformed")
	}
	stat, err := read("cpu.stat")
	if err != nil {
		return 0, 0, err
	}
	for _, line := range strings.Split(stat, "\n") {
		if value, ok := strings.CutPrefix(line, "usage_usec "); ok {
			usage, err := strconv.ParseUint(strings.TrimSpace(value), 10, 64)
			if err != nil {
				return 0, 0, err
			}
			return float64(quota) / float64(period), usage, nil
		}
	}
	return 0, 0, errors.New("cpu.stat has no usage_usec")
}
