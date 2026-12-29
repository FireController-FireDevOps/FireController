package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/FireController-FireDevOps/FireController/internal/client"
)

type commandTestService struct {
	waits   []client.CommandWait
	reports map[string]*int
	fail    bool
}

func (s *commandTestService) CommandWaits(_ context.Context, _, after string) (client.CommandWaitPage, error) {
	for i, wait := range s.waits { // one per page
		if wait.BlockerID > after {
			page := client.CommandWaitPage{Items: []client.CommandWait{wait}}
			if i < len(s.waits)-1 {
				page.NextAfter = wait.BlockerID
			}
			return page, nil
		}
	}
	return client.CommandWaitPage{Items: []client.CommandWait{}}, nil
}

func (s *commandTestService) ReportCommandEnded(_ context.Context, _, _, blocker string, exit *int) error {
	if s.fail {
		return errors.New("offline")
	}
	s.reports[blocker] = exit
	return nil
}

func TestCheckCommandsReportsOnlyWhatEnded(t *testing.T) {
	script := filepath.Join(t.TempDir(), "lookup")
	// The ID picks the answer: done, failed, still running, or a killed lookup.
	if err := os.WriteFile(script, []byte("#!/bin/sh\ncase \"$2\" in done) exit 0;; failed) exit 3;; running) exit 76;; killed) kill -9 $$;; esac\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	service := &commandTestService{reports: map[string]*int{}, waits: []client.CommandWait{
		{BlockerID: "a", CommandID: "done"}, {BlockerID: "b", CommandID: "failed"}, {BlockerID: "c", CommandID: "running"}, {BlockerID: "d", CommandID: "killed"}}}
	config := &Config{Host: "workshop", CommandStatus: []string{script, "--result", "{id}"}, CommandUnfinished: 76}
	service.fail = true
	if err := checkCommands(t.Context(), config, service, map[string]bool{}); err == nil {
		t.Fatal("a failed report must be retried, not forgotten")
	}
	service.fail = false
	if err := checkCommands(t.Context(), config, service, map[string]bool{}); err != nil {
		t.Fatal(err)
	}
	if len(service.reports) != 2 || *service.reports["a"] != 0 || *service.reports["b"] != 3 {
		t.Fatalf("reports = %v", service.reports)
	}
	// A machine that can't look commands up says so, or its worker would sleep to the limit.
	service.reports = map[string]*int{}
	if err := checkCommands(t.Context(), &Config{Host: "workshop"}, service, map[string]bool{}); err != nil || len(service.reports) != 4 || service.reports["c"] != nil {
		t.Fatalf("reports = %v, %v", service.reports, err)
	}
	// A lookup program that is missing is not an ended command.
	service.reports = map[string]*int{}
	config.CommandStatus[0] = script + "-missing"
	if err := checkCommands(t.Context(), config, service, map[string]bool{}); err != nil || len(service.reports) != 0 {
		t.Fatalf("reports = %v, %v", service.reports, err)
	}
}

func TestCommandStatusConfig(t *testing.T) {
	for _, tc := range []struct {
		status []string
		exit   int
		valid  bool
	}{{nil, 0, true}, {[]string{"/bin/heavy", "--result", "{id}"}, 76, true}, {[]string{"heavy", "{id}"}, 76, false}, {[]string{"/bin/heavy"}, 76, false}, {[]string{"/bin/heavy", "{id}"}, 0, false}} {
		if err := (&Config{Host: "h", CommandStatus: tc.status, CommandUnfinished: tc.exit}).validate(); (err == nil) != tc.valid {
			t.Errorf("%v exit %d: %v", tc.status, tc.exit, err)
		}
	}
}
