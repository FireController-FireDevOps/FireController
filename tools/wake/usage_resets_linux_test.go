package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/computers"
)

func TestWeeklyBoundaryAndEarlyRefill(t *testing.T) {
	var s resetSchedule
	const base = 1800000000
	const reset = base + 3600
	s.observe(base, reset, 5)
	s.Extra = []int64{base + 300, base + 400}
	s.observe(base+100, reset, 98)
	s.observe(base+100, reset, 100)
	if len(s.Extra) != 1 || s.Extra[0] != base+400 {
		t.Fatal(s)
	}
	if s.expected(reset-1, true) != nil {
		t.Fatal("expired extras or premature estimate")
	}
	if next := s.expected(reset, true); next == nil || next.Weekly != reset+weekSeconds {
		t.Fatal(next)
	}
	if s.expected(reset, false) != nil || s.expected(reset+weekSeconds, true) != nil {
		t.Fatal("unsupported projection")
	}
	s.observe(reset+1, reset+weekSeconds, 100)
	if next := s.expected(reset+weekSeconds, true); next == nil || next.Weekly != reset+2*weekSeconds {
		t.Fatal(next)
	}
	moved := int64(reset + 2*weekSeconds - 120)
	s.observe(reset+weekSeconds+1, moved, 100)
	if s.expected(moved, true) != nil {
		t.Fatal("weekly time moved")
	}
}

func TestLocalResetCommand(t *testing.T) {
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	home := t.TempDir()
	now := time.Unix(1800000000, 0)
	when := now.Add(time.Hour).Format(time.RFC3339)
	run := func(args ...string) {
		t.Helper()
		if err := editResets(home, args, now); err != nil {
			t.Fatal(err)
		}
	}
	run("claude", "extra", when, "3")
	run("claude", "extra", when)
	run("claude", "weekly", when)
	sampler := computerSampler{disk: home}
	var report computers.Report
	sampler.expectedResets(&report, nil, now.Unix())
	first := report.ClaudeResets
	if first == nil || first.Weekly != now.Unix()+3600 || len(first.Extra) != 3 {
		t.Fatal(first)
	}
	report.Claude = &computers.ClaudeUsage{Sampled: now.Unix(), Windows: []computers.ClaudeWindow{{Minutes: 10080, Reset: now.Unix() + 1800, Left: 2}}}
	sampler.expectedResets(&report, nil, now.Unix())
	if report.ClaudeResets.Weekly != 0 {
		t.Fatal("manual reset displaced provider")
	}
	for _, args := range [][]string{{"claude", "weekly", when}, {"claude", "extra", when, "32"}, {"claude", "extra", "yesterday"}, {"codex", "weekly", when}, {"other", "extra", when}} {
		if editResets(home, args, now) == nil {
			t.Fatal(args)
		}
	}
	run("claude", "extra", "clear")
	sampler.expectedResets(&report, nil, now.Unix())
	if report.ClaudeResets != nil {
		t.Fatal(report.ClaudeResets)
	}
}

func TestCodexScheduleStaysWithLocalAccount(t *testing.T) {
	home := t.TempDir()
	now := time.Unix(1800000000, 0)
	sample := usageSample{Account: "private-login", Session: "series", CodexUsage: computers.CodexUsage{Sampled: now.Unix(), Windows: []computers.UsageWindow{{Minutes: 10080, Left: 3}}}}
	path := filepath.Join(home, ".local", "state", "fc-wake", "usage.json")
	if err := saveUsage(path, sample); err != nil {
		t.Fatal(err)
	}
	args := []string{"codex", "extra", now.Add(2 * time.Hour).Format(time.RFC3339)}
	if err := editResets(home, args, now); err != nil {
		t.Fatal(err)
	}
	if err := editResets(home, args, now.Add(time.Hour)); err == nil {
		t.Fatal("accepted stale account")
	}
	sampler := computerSampler{disk: home}
	var report computers.Report
	sampler.expectedResets(&report, &sample, now.Unix())
	data, _ := json.Marshal(report)
	if report.CodexResets == nil || strings.Contains(string(data), sample.Account) {
		t.Fatal(string(data))
	}
	info, err := os.Stat(filepath.Join(filepath.Dir(path), "reset-codex-private-login.json"))
	if err != nil || info.Mode().Perm() != 0600 {
		t.Fatal(err)
	}
	sample.Account = "second"
	sampler.expectedResets(&report, &sample, now.Unix())
	if report.CodexResets != nil {
		t.Fatal("wrong account")
	}
}

func TestExtraRefillAfterManualWeeklyBoundary(t *testing.T) {
	const base = 1800000000
	s := resetSchedule{Manual: base, Observed: base - 100, Left: 1, Extra: []int64{base + 3600}}
	s.observe(base+1, 0, 90)
	if len(s.Extra) != 1 {
		t.Fatal("ordinary weekly refill consumed an extra")
	}
	s.observe(base+2, 0, 20)
	s.observe(base+3, 0, 90)
	if len(s.Extra) != 0 || s.expected(base+4, true).Weekly != base+weekSeconds {
		t.Fatal(s)
	}
}
