package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/computers"
)

func TestClaudeStatusLineOnlyPublishesUsage(t *testing.T) {
	home := t.TempDir()
	now := time.Unix(1800000000, 0)
	observe := func(session string, ms int, elapsed time.Duration, limits string) {
		t.Helper()
		observeClaude(home, strings.NewReader(fmt.Sprintf(`{"session_id":%q,"cwd":"private-path","cost":{"total_api_duration_ms":%d},"rate_limits":%s}`, session, ms, limits)), now.Add(elapsed))
	}
	const both = `{"five_hour":{"used_percentage":23.5,"resets_at":1800001000},"seven_day":{"used_percentage":100,"resets_at":1800090000}}`
	observe("private-session", 1, 0, both)
	u := lastClaudeUsage(home, now)
	if u == nil || len(u.Windows) != 2 || u.Windows[0].Left != 76.5 || u.Windows[1].Left != 0 || u.Windows[1].Minutes != 10080 {
		t.Fatal(u)
	}
	path := claudeUsagePath(home)
	info, err := os.Stat(path)
	if err != nil || info.Mode().Perm() != 0600 {
		t.Fatal(info, err)
	}
	data, err := os.ReadFile(path)
	if err != nil || strings.Contains(string(data), "private-") {
		t.Fatal("private input retained", err)
	}
	wire, _ := json.Marshal(u)
	if strings.Contains(string(wire), "api_ms") || strings.Contains(string(wire), "key") {
		t.Fatal("session metadata in report")
	}
	for _, invalid := range []string{`null`, `{}`, `{"five_hour":{"used_percentage":null,"resets_at":1800001000}}`, `{"five_hour":{"used_percentage":101,"resets_at":1800001000}}`, `{"seven_day":{"used_percentage":12,"resets_at":1800000000}}`, `{"seven_day":{"used_percentage":12,"resets_at":1800000000000}}`, `bad`} {
		observe("private-session", 2, time.Minute, invalid)
	}
	observe("private-session", 1, 2*time.Minute, both)
	u = lastClaudeUsage(home, now.Add(30*time.Minute))
	if u == nil || u.Sampled != now.Unix() || len(u.Windows) != 1 || u.Windows[0].Minutes != 10080 {
		t.Fatal("idle redraw or expired window", u)
	}
	observe("other-session", 4, 31*time.Minute, `{"five_hour":{"used_percentage":0,"resets_at":1800009000}}`)
	observe("private-session", 1, 32*time.Minute, both)
	u = lastClaudeUsage(home, now.Add(32*time.Minute))
	if u == nil || len(u.Windows) != 1 || u.Windows[0].Left != 100 || u.Sampled != now.Unix()+31*60 {
		t.Fatal("mixed sessions", u)
	}
	observe("other-session", 5, 33*time.Minute, `{"five_hour":{"used_percentage":45,"resets_at":1800009000}}`)
	u = lastClaudeUsage(home, now.Add(33*time.Minute))
	if u == nil || u.Windows[0].Left != 55 || lastClaudeUsage(home, time.Unix(1800009000, 0)) != nil {
		t.Fatal("next reading or expiry", u)
	}
}

func TestClaudeStatusLineIgnoresInvalidFiles(t *testing.T) {
	home := t.TempDir()
	if lastClaudeUsage(home, time.Now()) != nil {
		t.Fatal("missing file")
	}
	if err := savePrivateJSON(claudeUsagePath(home), "bad"); err != nil {
		t.Fatal(err)
	}
	if lastClaudeUsage(home, time.Now()) != nil {
		t.Fatal("malformed file")
	}
}

func TestClaudeStatusReachesComputerReport(t *testing.T) {
	root := t.TempDir()
	now := time.Now().Add(-time.Hour)
	input := fmt.Sprintf(`{"session_id":"private-session","cost":{"total_api_duration_ms":200},"rate_limits":{"seven_day":{"used_percentage":71.6,"resets_at":%d}}}`, now.Unix()+90000)
	observeClaude(root, strings.NewReader(input), now)
	if err := os.WriteFile(filepath.Join(root, "meminfo"), []byte("MemTotal: 10240000 kB\nMemAvailable: 5120000 kB\n"), 0600); err != nil {
		t.Fatal(err)
	}
	src := &computerSampler{proc: root, cgroup: root, disk: root, sessions: root, name: "Desk"}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	service := &fakeComputerService{answer: func(int) (computers.Order, error) {
		cancel()
		return computers.Order{State: computers.OK}, nil
	}}
	followComputer(t.Context(), ctx, &Config{Host: "desk"}, "project", service, src)
	if len(service.reports) != 1 {
		t.Fatal("missing computer report")
	}
	report := service.reports[0]
	if !report.Valid() || report.Claude == nil || report.Claude.Sampled != now.Unix() || report.Claude.Windows[0].Left != 28.4 {
		t.Fatal(report)
	}
}

func TestOldRedrawCannotReplaceFreshSession(t *testing.T) {
	home := t.TempDir()
	now := time.Unix(1800000000, 0)
	used := 10.0
	week := &claudeLimit{Used: &used, Reset: now.Add(7 * 24 * time.Hour).Unix()}
	for i := 0; i <= 128; i++ {
		storeClaude(home, now.Add(time.Duration(i)*time.Second), nil, week, fmt.Sprint(i), 1)
	}
	storeClaude(home, now.Add(time.Hour), nil, week, "0", 1)
	if sample := lastClaudeUsage(home, now.Add(time.Hour)); sample == nil || sample.Sampled != now.Unix()+128 {
		t.Fatalf("redraw changed reading: %+v", sample)
	}
}

func TestFreshClaudeReadingReplacesCorruptPrivateCache(t *testing.T) {
	home := t.TempDir()
	path := claudeUsagePath(home)
	if err := savePrivateJSON(path, "bad"); err != nil {
		t.Fatal(err)
	}
	now := time.Unix(1800000000, 0)
	used := 10.0
	window := &claudeLimit{Used: &used, Reset: now.Unix() + 300}
	storeClaude(home, now, window, nil, "", 0)
	if got := lastClaudeUsage(home, now); got == nil || got.Sampled != now.Unix() {
		t.Fatal("cache did not recover")
	}
	storeClaude(home, now.Add(-time.Minute), window, nil, "", 0)
	if got := lastClaudeUsage(home, now); got == nil || got.Sampled != now.Unix() {
		t.Fatal("older sample displaced newer reading")
	}
}

func TestClaudeInvalidLatestCannotBlockNewReading(t *testing.T) {
	home := t.TempDir()
	now := time.Unix(1800000000, 0)
	if err := savePrivateJSON(claudeUsagePath(home), claudeState{Latest: computers.ClaudeUsage{Sampled: 253402300799}}); err != nil {
		t.Fatal(err)
	}
	observeClaude(home, strings.NewReader(`{"session_id":"test","cost":{"total_api_duration_ms":1},"rate_limits":{"five_hour":{"used_percentage":8,"resets_at":1800001000}}}`), now)
	if got := lastClaudeUsage(home, now); got == nil || got.Sampled != now.Unix() {
		t.Fatal("valid reading blocked by unusable timestamp")
	}
}

func TestClaudeReadingRecoversAfterClockGoesBack(t *testing.T) {
	home := t.TempDir()
	now := time.Unix(1800000000, 0)
	used := 10.0
	week := &claudeLimit{Used: &used, Reset: now.Add(6 * 24 * time.Hour).Unix()}
	storeClaude(home, now, nil, week, "", 0)
	storeClaude(home, now.Add(-computers.ClockSkew*time.Second), nil, week, "", 0)
	if got := lastClaudeUsage(home, now); got == nil || got.Sampled != now.Unix() {
		t.Fatal("an older reading replaced one that is still shown", got)
	}
	now = now.Add(-2 * time.Hour)
	storeClaude(home, now, nil, week, "", 0)
	if got := lastClaudeUsage(home, now); got == nil || got.Sampled != now.Unix() {
		t.Fatal("a reading from the future blocked new ones", got)
	}
}
