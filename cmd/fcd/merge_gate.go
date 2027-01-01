package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/core"
	"github.com/FireController-FireDevOps/FireController/internal/mergegate"
	"github.com/FireController-FireDevOps/FireController/internal/reviewexec"
	"github.com/FireController-FireDevOps/FireController/internal/reviewprovider"
	"github.com/FireController-FireDevOps/FireController/internal/strictjson"
)

type mergeGateConfig struct {
	publisher *mergegate.GitHubApp
	projects  []mergeGateProject
}

type mergeGateProject struct {
	project mergegate.Project
	gate    *mergegate.Reconciler
	// installation is the App's installation on the repository's account.
	installation int64
}

var mergeGateProjectID = regexp.MustCompile(`^project_[a-f0-9]{32}$`)
var mergeGateRepository = regexp.MustCompile(`^[A-Za-z0-9_-]+/[A-Za-z0-9_.-]+$`)

func loadMergeGateConfig(path, dataDir string) (mergeGateConfig, error) {
	if path == "" {
		return mergeGateConfig{}, nil
	}
	invalid := func() (mergeGateConfig, error) {
		return mergeGateConfig{}, core.Fail("configuration_invalid", "The private GitHub merge gate configuration, App key or revocation journal is invalid.", 500)
	}
	data, err := readMergeGateFile(path)
	if err != nil || strictjson.Validate(data) != nil {
		return invalid()
	}
	var file struct {
		AppID          int64  `json:"app_id"`
		InstallationID int64  `json:"installation_id"`
		PrivateKeyFile string `json:"private_key_file"`
		Projects       []struct {
			ID           string `json:"project_id"`
			Repository   string `json:"repository"`
			RepositoryID int64  `json:"repository_id"`
			// InstallationID is optional: the App's installation on the
			// account that owns this repository. It defaults to the
			// top-level installation_id.
			InstallationID int64  `json:"installation_id"`
			Branch         string `json:"default_branch"`
			// AcceptPreviousBase is optional; see mergegate.Project.
			AcceptPreviousBase bool `json:"accept_previous_base"`
			// ReviewRace is optional; see mergegate.Project.
			ReviewRace *struct {
				Workflow string `json:"workflow"`
				Check    string `json:"check"`
			} `json:"review_race"`
			NativeChecks []struct {
				Context string `json:"context"`
				// AppID must be written out: zero accepts any App.
				AppID *int64 `json:"app_id"`
			} `json:"native_checks"`
		} `json:"projects"`
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if dec.Decode(&file) != nil || len(file.Projects) == 0 || len(file.Projects) > 4 {
		return invalid()
	}
	key, err := readMergeGateFile(file.PrivateKeyFile)
	if err != nil {
		return invalid()
	}
	defer clear(key)
	var config mergeGateConfig
	ids, repositories := map[string]bool{}, map[string]bool{}
	for _, p := range file.Projects {
		installation := file.InstallationID
		if p.InstallationID != 0 {
			installation = p.InstallationID
		}
		if installation <= 0 {
			return invalid()
		}
		repo := strings.ToLower(p.Repository)
		if !mergeGateProjectID.MatchString(p.ID) || p.RepositoryID <= 0 || ids[p.ID] || repositories[repo] ||
			!mergeGateRepository.MatchString(p.Repository) || strings.HasSuffix(repo, "/.") || strings.HasSuffix(repo, "/..") ||
			p.Branch == "" || strings.TrimSpace(p.Branch) != p.Branch || len(p.Branch) > 255 ||
			len(p.NativeChecks) == 0 || len(p.NativeChecks) > 128 {
			return invalid()
		}
		ids[p.ID], repositories[repo] = true, true
		project := mergegate.Project{ID: p.ID, Repository: p.Repository, RepositoryID: p.RepositoryID, Branch: p.Branch, AcceptPreviousBase: p.AcceptPreviousBase}
		if race := p.ReviewRace; race != nil {
			required := false
			for _, check := range p.NativeChecks {
				required = required || check.Context == race.Check
			}
			if !required || race.Workflow == "" || strings.ContainsAny(race.Workflow, "/?#% ") || len(race.Workflow) > 255 {
				return invalid()
			}
			project.ReviewRace = mergegate.ReviewRace{Workflow: race.Workflow, Check: race.Check}
		}
		contexts := map[string]bool{}
		for _, check := range p.NativeChecks {
			label := strings.ToLower(check.Context)
			if label == "" || strings.TrimSpace(label) != label || strings.EqualFold(label, mergegate.CheckName) ||
				len(label) > 255 || contexts[label] || check.AppID == nil || *check.AppID < 0 {
				return invalid()
			}
			contexts[label] = true
			project.NativeChecks = append(project.NativeChecks, reviewprovider.RequiredCheck{Context: check.Context, AppID: *check.AppID})
		}
		gate, err := mergegate.NewReconciler(filepath.Join(dataDir, "merge-gate-"+p.ID+".json"), p.RepositoryID)
		if err != nil {
			return invalid()
		}
		config.projects = append(config.projects, mergeGateProject{project, gate, installation})
	}
	installations := make(map[string]int64, len(config.projects))
	for _, p := range config.projects {
		installations[p.project.Repository] = p.installation
	}
	if config.publisher, err = mergegate.NewGitHubApp(file.AppID, installations, key, nil); err != nil {
		return invalid()
	}
	for _, p := range config.projects {
		config.publisher.Recover(p.project.Repository, p.gate)
	}
	return config, nil
}

func readMergeGateFile(path string) ([]byte, error) {
	const limit = 64 << 10
	invalid := errors.New("merge gate file is not a private regular file")
	if !filepath.IsAbs(path) {
		return nil, invalid
	}
	before, err := os.Lstat(path)
	if err != nil || !before.Mode().IsRegular() || runtime.GOOS != "windows" && before.Mode().Perm()&0077 != 0 || before.Size() > limit {
		return nil, invalid
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, invalid
	}
	defer f.Close()
	opened, err := f.Stat()
	if err != nil || !os.SameFile(before, opened) || runtime.GOOS != "windows" && opened.Mode().Perm()&0077 != 0 {
		return nil, invalid
	}
	data, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil || len(data) > limit {
		return nil, invalid
	}
	return data, nil
}

func startMergeGate(ctx context.Context, config mergeGateConfig, execution *reviewexec.Engine, drivers map[string]reviewexec.Driver, stderr io.Writer) <-chan struct{} {
	if config.publisher == nil {
		return nil
	}
	lookup := func(id string) mergegate.Source {
		provider, ok := drivers[id].(sourceReaderProvider)
		if !ok {
			return nil
		}
		reader, _ := provider.SourceReader().(mergegate.Source)
		return reader
	}
	for _, p := range config.projects {
		id := p.project.ID
		execution.WatchMergeGate(id, p.project.Branch)
		p.gate.OnWithdrawn(func(ctx context.Context, numbers []int64) {
			if err := execution.MergeGateWithdrawn(ctx, id, numbers); err != nil {
				diagnostic(stderr, "merge_gate_label_failed", "A PR whose merge gate is being rechecked could not be marked so.")
			}
		})
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		timer := time.NewTimer(0)
		defer timer.Stop()
		// A full proof pass runs every few minutes. Between passes a cheap
		// inventory sweep revokes approvals whose group changed, so a lower
		// slice does not keep a success for long after its stack top moves.
		// While a merge waits or an approval is being proved again, every
		// wake-up is a full pass and they come sooner.
		const fullEvery, sweepEvery, busyEvery = 3 * time.Minute, 30 * time.Second, 20 * time.Second
		var nextFull time.Time
		for {
			woken := false
			select {
			case <-ctx.Done():
				return
			case <-timer.C:
			case <-execution.MergeGateWake():
				woken = true
			}
			full := !woken && !time.Now().Before(nextFull)
			busy := false
			for _, p := range config.projects {
				if ctx.Err() != nil {
					return
				}
				var err error
				refresh := full || execution.MergeGateBusy(p.project.ID)
				switch {
				case refresh: // The full pass below also withdraws what moved.
				case woken:
					// A finding was routed or settled. Only a changed hold on a
					// front PR is worth a full pass.
					pass, cancel := context.WithTimeout(ctx, 10*time.Second)
					refresh = p.gate.ReviewChanged(pass, execution)
					cancel()
				default:
					pass, cancel := context.WithTimeout(ctx, time.Minute)
					refresh, err = p.gate.Sweep(pass, execution, lookup, config.publisher, p.project)
					cancel()
				}
				// A regenerated test merge needs its success republished now:
				// until then GitHub refuses the merge for the missing status.
				if refresh && err == nil {
					started := time.Now()
					pass, cancel := context.WithTimeout(ctx, 2*time.Minute)
					err = p.gate.Reconcile(pass, execution, lookup, config.publisher, p.project)
					cancel()
					// Merges that were waiting for this pass go ahead or are dropped.
					if failed := execution.MergeGateChecked(ctx, p.project.ID, started, p.gate.States()); failed != nil && ctx.Err() == nil {
						diagnostic(stderr, "merge_wait_unavailable", "Waiting merges could not be checked; the next merge gate pass tries again.")
					}
				}
				busy = busy || execution.MergeGateBusy(p.project.ID)
				if err != nil && ctx.Err() == nil {
					diagnostic(stderr, "merge_gate_unavailable", "GitHub merge gate reconciliation was incomplete. Check configured project, provider access and GitHub signal state.")
				}
			}
			if full {
				nextFull = time.Now().Add(fullEvery)
			}
			// The timer keeps running after a wake, so wakes can't delay the sweep.
			// A busy gate moves it closer.
			if busy {
				timer.Reset(busyEvery)
			} else if !woken {
				timer.Reset(sweepEvery)
			}
		}
	}()
	return done
}
