package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const usageReply = `{"type":"system","subtype":"init"}
{"type":"assistant","message":{"content":"private text"},"usage_report":{"rate_limits":{"limits":[
{"kind":"weekly_all","percent":93,"resets_at":"2027-01-16T08:00:00Z"},
{"kind":"weekly_scoped","percent":0,"resets_at":"2027-01-16T08:00:00Z"},
{"kind":"session","percent":2.5,"resets_at":"2027-01-15T10:00:00.000+01:00"}]}}}
{"type":"result","subtype":"success","usage":{"input_tokens":0,"output_tokens":0},"total_cost_usd":0}`

func mockUsage(t *testing.T, home string) {
	t.Helper()
	t.Setenv("PATH", home)
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	const command = `#!/bin/sh
[ "$*" = "-p /usage --output-format stream-json --verbose" ] || exit 2
if read -r line; then exit 3; fi
printf '%s' "$REPLY"
exit "${STATUS:-0}"
`
	if err := os.WriteFile(filepath.Join(home, "claude"), []byte(command), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("STATUS", "0")
}

func TestClaudeRefreshKeepsAgeOnFailure(t *testing.T) {
	home := t.TempDir()
	mockUsage(t, home)
	now := time.Unix(1800000000, 0)
	observeClaude(home, strings.NewReader(`{"session_id":"redraw","cost":{"total_api_duration_ms":2},"rate_limits":{"five_hour":{"used_percentage":50,"resets_at":1800001000}}}`), now.Add(-time.Minute))
	t.Setenv("REPLY", usageReply)
	if refreshClaude(t.Context(), home, now) {
		t.Fatal("charged")
	}
	check := func() {
		t.Helper()
		sample := lastClaudeUsage(home, now.Add(time.Minute))
		if sample == nil || sample.Sampled != now.Unix() || len(sample.Windows) != 2 || sample.Windows[0].Left != 97.5 || sample.Windows[0].Reset != 1800003600 || sample.Windows[1].Left != 7 || sample.Windows[1].Reset != 1800086400 {
			t.Fatal(sample)
		}
	}
	check()
	data, err := os.ReadFile(claudeUsagePath(home))
	if err != nil || strings.Contains(string(data), "private") || !strings.Contains(string(data), "api_ms") {
		t.Fatal("raw output saved or status line state lost", err)
	}
	for _, invalid := range []string{usageReply + "{", `{"type":"assistant"}`, strings.Replace(usageReply, "assistant", "user", 1), strings.Replace(usageReply, "success", "error", 1), strings.Replace(usageReply, "2027-01-16T08:00:00Z", "bad", 1), usageReply} {
		if invalid == usageReply {
			t.Setenv("STATUS", "1")
		}
		t.Setenv("REPLY", invalid)
		if refreshClaude(t.Context(), home, now.Add(time.Minute)) {
			t.Fatal("wrongly stopped")
		}
		check()
	}
}

func TestClaudeRefreshStopsOnModelUseAcrossRestart(t *testing.T) {
	for _, report := range []string{
		strings.Replace(usageReply, `"input_tokens":0`, `"input_tokens":1`, 1),
		`{"type":"assistant","message":{"usage":{"cache_read_input_tokens":12}}}`,
		`{"type":"result","modelUsage":{"test":{"outputTokens":1}}}`,
		`{"type":"result","total_cost_usd":0.1}`,
	} {
		if _, _, spent := claudeReport(strings.NewReader(report)); !spent {
			t.Fatal("missed model use")
		}
	}
	home := t.TempDir()
	mockUsage(t, home)
	t.Setenv("REPLY", strings.Replace(usageReply, `"output_tokens":0`, `"output_tokens":1`, 1))
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	watchClaudeUsage(ctx, home)
	if _, err := os.Stat(filepath.Join(filepath.Dir(claudeUsagePath(home)), "claude-usage-stopped")); err != nil {
		t.Fatal(err)
	}
	t.Setenv("REPLY", usageReply)
	watchClaudeUsage(ctx, home)
	if ctx.Err() != nil {
		t.Fatal("timer did not stop")
	}
	if _, err := os.Stat(claudeUsagePath(home)); !os.IsNotExist(err) {
		t.Fatal("persisted a charged reading")
	}
}

func TestBadLimitCannotHideChargedResult(t *testing.T) {
	input := strings.Replace(usageReply, "2027-01-16T08:00:00Z", "not a time", 1)
	input = strings.Replace(input, `"output_tokens":0`, `"output_tokens":1`, 1)
	if _, _, spent := claudeReport(strings.NewReader(input)); !spent {
		t.Fatal("missed charge after malformed limit")
	}
}

func TestClaudeMalformedAccountingStillScansForSpend(t *testing.T) {
	const bad = "{\"usage\":{\"input_tokens\":\"unknown\"}}"
	for _, charge := range []string{
		"{\"type\":\"result\",\"total_cost_usd\":0.1}",
		"{\"usage\":{\"input_tokens\":\"unknown\",\"output_tokens\":2}}",
		"{\"type\":\"assistant\",\"usage_report\":{\"session\":{\"total_cost_usd\":0.2}}}",
	} {
		if _, _, spent := claudeReport(strings.NewReader(bad + "\n" + charge)); !spent {
			t.Errorf("missed charge in %s", charge)
		}
	}
	if five, week, spent := claudeReport(strings.NewReader(bad + "\n" + usageReply)); five != nil || week != nil || spent {
		t.Fatal("incomplete accounting should discard the reading and leave the scheduled retry in place")
	}
}

func TestClaudeRefreshStopsOnOutputOverflow(t *testing.T) {
	home := t.TempDir()
	mockUsage(t, home)
	// No provider or real usage command. One oversized stream with the charge at the end.
	const command = `#!/bin/sh
printf '%1048577s' ' '
printf '%s\n' '{"type":"result","total_cost_usd":0.1}'
`
	if err := os.WriteFile(filepath.Join(home, "claude"), []byte(command), 0700); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	watchClaudeUsage(ctx, home)
	if ctx.Err() != nil {
		t.Fatal("overflow did not stop scheduled refresh")
	}
	if _, err := os.Stat(filepath.Join(filepath.Dir(claudeUsagePath(home)), "claude-usage-stopped")); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(claudeUsagePath(home)); !os.IsNotExist(err) {
		t.Fatal("persisted incomplete accounting")
	}
}
