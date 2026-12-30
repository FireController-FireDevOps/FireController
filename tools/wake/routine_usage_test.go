package main

import (
	"context"
	"testing"

	"github.com/FireController-FireDevOps/FireController/internal/client"
)

func TestRoutineUsageSentOnlyOnce(t *testing.T) {
	config := &Config{RoutineRuns: []string{"*"}, hostWakeSources: []profileRef{{}}}
	calls := 0
	g := &usageGate{config: config, send: func(context.Context, *Config, client.WakeLocation, string) error { calls++; return nil }}
	chat := outageChat{Kind: "routine", Target: "trig_one"}
	told := func() bool { ok, _ := g.tell(t.Context(), chat, usageBackText()); return ok }
	if config.usageRoutine("") != "*" || !told() || calls != 0 {
		t.Fatal("duplicate direct wake")
	}
	config.RoutineTokens = map[string]string{chat.Target: "file"}
	if config.usageRoutine(chat.Target) != "?" || !told() || calls != 1 {
		t.Fatal("lost token wake")
	}
	config.RoutineRuns = []string{"trig_two"}
	if config.usageRoutine("trig_two") != "trig_two" || config.usageRoutine("trig_three") != "?" {
		t.Fatal("wrong routine")
	}
	config.hostWakeSources = nil
	chat.Target = "trig_two"
	if !told() || calls != 2 {
		t.Fatal("lost standalone wake")
	}
}
