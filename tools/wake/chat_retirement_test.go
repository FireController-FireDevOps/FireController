package main

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/FireController-FireDevOps/FireController/internal/client"
)

const lifecycleTestChat = "01a269e4-ac27-7e73-83b5-8acd389e6481"

type lifecycleFixture struct {
	workers map[string]client.Worker
	claims  map[string]client.WakeLocation
}

func (f *lifecycleFixture) WorkersWithRetired(context.Context, client.PageOptions, bool) (client.Page[client.Worker], error) {
	return client.Page[client.Worker]{}, errors.New("unexpected worker inventory read")
}

func (f *lifecycleFixture) WakeLocation(_ context.Context, worker ...string) (client.WakeLocation, error) {
	return f.claims[worker[0]], nil
}

func (f *lifecycleFixture) WorkerRetirement(_ context.Context, worker string) (client.WorkerRetirement, error) {
	return client.WorkerRetirement{Retired: f.workers[worker].Retired}, nil
}

func TestCodexRetirementAndRestoreAcrossPolls(t *testing.T) {
	for _, tc := range []struct {
		name          string
		shared        bool
		manualArchive bool
		failedWrite   bool
		unenrolled    bool
	}{
		{name: "ordinary"},
		{name: "shared across projects", shared: true},
		{name: "preexisting archive", manualArchive: true},
		{name: "lost command response", failedWrite: true},
		{name: "no host wake claim", unenrolled: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			loc := client.WakeLocation{Kind: "codex", Target: lifecycleTestChat, Host: "desktop", HostWake: !tc.unenrolled}
			f := &lifecycleFixture{
				workers: map[string]client.Worker{"retiring": {ID: "retiring"}, "previously-retired": {ID: "previously-retired", Retired: true}},
				claims:  map[string]client.WakeLocation{"retiring": loc, "previously-retired": {Kind: "codex", Target: "01a269e4-ac27-7e73-83b5-8acd389e6482", Host: "desktop", HostWake: true}},
			}
			managed := &chatRetirementProject{key: "project1", manage: true, service: f}
			other := &lifecycleFixture{
				workers: map[string]client.Worker{"other": {ID: "other"}},
				claims:  map[string]client.WakeLocation{"other": loc},
			}
			observed := &chatRetirementProject{key: "project2", service: other}
			projects := map[string]*chatRetirementProject{managed.key: managed}
			if tc.shared {
				projects[observed.key] = observed
			}
			state := chatRetirementState{}
			archived := tc.manualArchive
			var actions []bool
			read := func(string) (bool, error) { return archived, nil }
			change := func(_ context.Context, target string, archive, _ bool) error {
				if target != lifecycleTestChat {
					t.Fatalf("acted on an earlier retirement: %s", target)
				}
				if archive && state[managed.key]["retiring"].Target != target {
					t.Fatal("archive began before its target was recorded")
				}
				actions = append(actions, archive)
				archived = archive
				if tc.failedWrite && archive {
					return errors.New("lost response")
				}
				return nil
			}
			poll := func(retired, sharedRetired bool) error {
				f.workers["retiring"] = client.Worker{ID: "retiring", Retired: retired}
				managed.workers = []client.Worker{f.workers["retiring"], f.workers["previously-retired"]}
				other.workers["other"] = client.Worker{ID: "other", Retired: sharedRetired}
				observed.workers = []client.Worker{other.workers["other"]}
				return reconcileChatRetirements(t.Context(), "DESKTOP", projects, state, func() error { return nil }, read, change)
			}
			if err := poll(false, false); err != nil || len(actions) != 0 {
				t.Fatal("initial inventory acted on historical retirement", actions, err)
			}
			if tc.shared {
				if err := poll(true, false); err != nil || len(actions) != 0 {
					t.Fatal("retirement touched a chat still used by another project", actions, err)
				}
			}
			if err := poll(true, true); (err != nil) != tc.failedWrite {
				t.Fatal("unexpected archive outcome", err)
			}
			wantArchived := !tc.unenrolled
			if err := poll(true, true); err != nil || archived != wantArchived {
				t.Fatal("retirement did not settle", err)
			}
			if err := poll(false, true); err != nil {
				t.Fatal(err)
			}
			if tc.unenrolled {
				if len(actions) != 0 || archived {
					t.Fatal("changed a chat without a host wake claim", actions)
				}
			} else if tc.manualArchive {
				if len(actions) != 0 || !archived {
					t.Fatal("changed an archive the helper did not own", actions)
				}
			} else if !slices.Equal(actions, []bool{true, false}) || archived {
				t.Fatal("wanted one archive and one unarchive", actions, archived)
			}
		})
	}
}
