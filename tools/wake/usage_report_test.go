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

func TestCodexUsageReportMatchesLoginAndSpendPolicy(t *testing.T) {
	now := time.Unix(1800000000, 0)
	var reporter usageReporter
	read := func(before, after string, spend bool) computers.Report {
		t.Helper()
		u, err := readAccountUsage(func(method string, params, out any) error {
			if method == "account/read" {
				value := before
				before = after
				return json.Unmarshal([]byte(`{"account":{"email":"`+value+`","type":"chatgpt"}}`), out)
			}
			return json.Unmarshal([]byte(`{"rateLimits":{"primary":{"usedPercent":100,"windowDurationMins":300,"resetsAt":1800000600},"secondary":{"usedPercent":28,"windowDurationMins":10080},"credits":{"balance":"20.5","hasCredits":true}}}`), out)
		})
		if err != nil || !u.out {
			t.Fatal(err, u)
		}
		reporter.observe(now, u, spend)
		var report computers.Report
		reporter.attach(&report)
		body, _ := json.Marshal(report)
		if strings.Contains(string(body), "@") || u.account != "" && strings.Contains(string(body), u.account) {
			t.Fatal("published identity")
		}
		return report
	}
	a := read("a@example.org", "a@example.org", false)
	if a.Session == "" || a.Codex == nil || !a.Codex.Held || a.Codex.Expected != 1800000600 || a.Codex.Windows[1].Left != 72 || a.Codex.Balance != "20.5" {
		t.Fatal(a)
	}
	paid := read("a@example.org", "a@example.org", true)
	if paid.Session != a.Session || paid.Codex.Held || !paid.Codex.Reached {
		t.Fatal(paid)
	}
	if read("a@example.org", "b@example.org", false).Codex != nil || read("", "", false).Codex != nil {
		t.Fatal("reported an ambiguous login")
	}
	if b := read("b@example.org", "b@example.org", false); b.Session == "" || b.Session == a.Session {
		t.Fatal("mixed logins")
	}
}

func TestCodexHistoryKeepsSeparateAccountsAndExpires(t *testing.T) {
	path := filepath.Join(t.TempDir(), "usage.json")
	for _, s := range []usageSample{
		{Account: "a", CodexUsage: computers.CodexUsage{Sampled: 1}},
		{Account: "a", CodexUsage: computers.CodexUsage{Sampled: 1800000000}},
		{Account: "a", CodexUsage: computers.CodexUsage{Sampled: 1800000001}},
		{Account: "b", CodexUsage: computers.CodexUsage{Sampled: 1800000002}},
	} {
		if err := saveUsage(path, s); err != nil {
			t.Fatal(err)
		}
	}
	data, err := os.ReadFile(path)
	var got []usageSample
	if err != nil || json.Unmarshal(data, &got) != nil || len(got) != 2 || got[0].Sampled != 1800000001 || got[1].Account != "b" {
		t.Fatal(err, got)
	}
}
