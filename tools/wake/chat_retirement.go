package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/client"
	"github.com/FireController-FireDevOps/FireController/internal/core"
	"github.com/FireController-FireDevOps/FireController/internal/profile"
)

const chatRetirementPoll = 15 * time.Second

var codexChatID = regexp.MustCompile(`^[0-9a-f]{8}(-[0-9a-f]{4}){3}-[0-9a-f]{12}$`)

type chatRetirement struct {
	Retired bool
	Pending bool
	// Target is the helper's archive intent or confirmed archive. The intent
	// is recorded before issuing the command so a restart can verify it.
	Target string
}

type chatRetirementState map[string]map[string]chatRetirement

type chatRetirementClient interface {
	WorkersWithRetired(context.Context, client.PageOptions, bool) (client.Page[client.Worker], error)
	WakeLocation(context.Context, ...string) (client.WakeLocation, error)
	WorkerRetirement(context.Context, string) (client.WorkerRetirement, error)
}

type chatRetirementProject struct {
	key     string
	manage  bool
	service chatRetirementClient
	workers []client.Worker
}

func watchChatRetirements(ctx context.Context, config *Config, path string) {
	state := chatRetirementState{}
	if body, err := os.ReadFile(path); err == nil {
		if err := json.Unmarshal(body, &state); err != nil || state == nil {
			log.Printf("worker chat lifecycle: cannot read saved state")
			return
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		log.Printf("worker chat lifecycle: %v", err)
		return
	}
	var previousError string
	for ctx.Err() == nil {
		call, cancel := context.WithTimeout(ctx, time.Minute)
		if err := activity.RLock(ctx); err != nil {
			cancel()
			return
		}
		err := scanChatRetirements(call, config, state, func() error { return saveChatRetirements(path, state) })
		activity.RUnlock()
		cancel()
		if err != nil && ctx.Err() == nil && err.Error() != previousError {
			log.Printf("worker chat lifecycle: %v", err)
			previousError = err.Error()
		} else if err == nil {
			previousError = ""
		}
		if !hostWakeWait(ctx, chatRetirementPoll) {
			return
		}
	}
}

func scanChatRetirements(ctx context.Context, config *Config, state chatRetirementState, save func() error) error {
	projects := map[string]*chatRetirementProject{}
	for _, source := range config.hostWakeSources {
		binding, profileErr := profile.LoadBinding(source.file, source.name)
		if profileErr != nil {
			return profileErr
		}
		login, err := client.New(ctx, binding)
		if err != nil {
			return err
		}
		defer login.Close()
		visible, err := listHostWakeProjects(ctx, login)
		if err != nil {
			return err
		}
		for _, project := range visible {
			key := binding.Context.InstanceID + "/" + project.ID
			if known := projects[key]; known != nil && known.manage {
				continue
			}
			c, err := login.ForProject(project.ID)
			if err != nil {
				return err
			}
			manage := false
			if config.ProjectCheckouts[project.Handle] != "" {
				// The existing host-wake route checks the manager's grant.
				_, err = c.HostWakeAttention(ctx, config.Host, "", 1)
				var ce *client.Error
				if err != nil && (!errors.As(err, &ce) || ce.Status != 403) {
					return err
				}
				manage = err == nil
			}
			if projects[key] == nil || manage {
				projects[key] = &chatRetirementProject{key: key, manage: manage, service: c}
			}
		}
	}
	for _, project := range projects {
		if err := project.readWorkers(ctx); err != nil {
			return err
		}
	}
	err := reconcileChatRetirements(ctx, config.Host, projects, state, save, localCodexArchived, setCodexArchived)
	for _, project := range projects {
		if project.manage {
			if service, ok := project.service.(automaticChatRetirementClient); ok {
				err = errors.Join(err, checkTemporaryWorkerChats(ctx, service, config.Host, codexChatIdleForRetirement))
			}
		}
	}
	return err
}

func (p *chatRetirementProject) readWorkers(ctx context.Context) error {
	cursor := ""
	for range 100 {
		page, err := p.service.WorkersWithRetired(ctx, client.PageOptions{Limit: 100, Cursor: cursor}, true)
		if err != nil {
			return err
		}
		p.workers = append(p.workers, page.Items...)
		if !page.HasMore {
			return nil
		}
		if page.Cursor == "" || page.Cursor == cursor {
			return errors.New("incomplete worker inventory")
		}
		cursor = page.Cursor
	}
	return errors.New("worker inventory exceeds chat lifecycle budget")
}

func reconcileChatRetirements(ctx context.Context, host string, projects map[string]*chatRetirementProject, state chatRetirementState, save func() error, archived func(string) (bool, error), change func(context.Context, string, bool, bool) error) error {
	var activeChats map[string]bool
	loadActive := func() error {
		if activeChats != nil {
			return nil
		}
		claims := make(map[string]bool)
		for _, project := range projects {
			for _, worker := range project.workers {
				if worker.Retired {
					continue
				}
				loc, err := project.service.WakeLocation(ctx, worker.ID)
				if err != nil {
					return err
				}
				if loc.Kind == "codex" {
					claims[strings.ToLower(loc.Target)] = true
				}
			}
		}
		activeChats = claims
		return nil
	}
	owned := make(map[string]bool)
	for _, entries := range state {
		for _, value := range entries {
			if value.Target != "" {
				owned[value.Target] = true
			}
		}
	}
	var failures []error
	for _, project := range projects {
		if !project.manage {
			continue
		}
		entries, knownProject := state[project.key]
		if !knownProject {
			entries = make(map[string]chatRetirement, len(project.workers))
			state[project.key] = entries
		}
		changed := !knownProject
		for _, worker := range project.workers {
			value, known := entries[worker.ID]
			old := value
			if worker.Retired && !value.Retired && knownProject {
				value.Pending = true
			}
			value.Retired = worker.Retired
			if !worker.Retired && value.Target == "" {
				value.Pending = false
			}
			entries[worker.ID] = value
			changed = changed || !known || old != value
		}
		if changed {
			if err := save(); err != nil {
				return err
			}
		}
		for _, worker := range project.workers {
			value := entries[worker.ID]
			if !value.Pending && (value.Retired || value.Target == "") {
				continue
			}
			if value.Retired {
				if err := loadActive(); err != nil {
					return err
				}
			}
			err := reconcileWorkerChat(ctx, host, project.service, worker.ID, value, activeChats, owned, archived, change, func(next chatRetirement) error {
				prior := entries[worker.ID]
				entries[worker.ID] = next
				if err := save(); err != nil {
					entries[worker.ID] = prior
					return err
				}
				if next.Target != "" {
					owned[next.Target] = true
				}
				return nil
			})
			if err != nil {
				failures = append(failures, fmt.Errorf("%s: %w", worker.ID, err))
			}
		}
	}
	return errors.Join(failures...)
}

func reconcileWorkerChat(ctx context.Context, host string, service chatRetirementClient, worker string, state chatRetirement, activeChats, owned map[string]bool, archived func(string) (bool, error), change func(context.Context, string, bool, bool) error, save func(chatRetirement) error) error {
	current, err := service.WorkerRetirement(ctx, worker)
	if err != nil || current.Retired != state.Retired {
		return err
	}
	loc, err := service.WakeLocation(ctx, worker)
	if err != nil {
		return err
	}
	target := strings.ToLower(loc.Target)
	if !core.WakeHelperManagesChatArchive(loc.Kind, loc.HostWake) || !strings.EqualFold(loc.Host, host) || !codexChatID.MatchString(target) || state.Target != "" && state.Target != target {
		// The worker may have changed its claim since retirement. Leave
		// that earlier chat in the user's archive.
		return save(chatRetirement{Retired: state.Retired})
	}
	if state.Retired && activeChats[target] {
		return nil
	}
	isArchived, err := archived(target)
	if err != nil {
		return err
	}
	if state.Retired && isArchived && state.Target == "" && !owned[target] {
		return save(chatRetirement{Retired: true}) // manually archived
	}
	if isArchived != state.Retired {
		if state.Retired && state.Target == "" {
			state.Target = target
			if err := save(state); err != nil {
				return err
			}
		}
		if err := change(ctx, target, state.Retired, current.Automatic); err != nil {
			if errors.Is(err, errBusy) {
				return nil
			}
			return err
		}
		if state.Retired {
			log.Printf("worker chat lifecycle: archived Codex chat for %s", worker)
		} else {
			log.Printf("worker chat lifecycle: unarchived Codex chat for %s", worker)
		}
	}
	if state.Retired {
		return save(chatRetirement{Retired: true, Target: target})
	}
	return save(chatRetirement{})
}

func localCodexArchived(target string) (bool, error) {
	home := os.Getenv("CODEX_HOME")
	if home == "" {
		dir, err := os.UserHomeDir()
		if err != nil {
			return false, err
		}
		home = filepath.Join(dir, ".codex")
	}
	entries, err := os.ReadDir(filepath.Join(home, "archived_sessions"))
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	for _, entry := range entries {
		if entry.Type().IsRegular() && strings.HasPrefix(entry.Name(), "rollout-") && strings.HasSuffix(entry.Name(), "-"+target+".jsonl") {
			return true, nil
		}
	}
	return false, nil
}

func setCodexArchived(ctx context.Context, target string, archive, automatic bool) error {
	unlock, err := lockCodexQueue(ctx, target)
	if err != nil {
		return err
	}
	defer unlock()
	if archive && automatic && !codexChatIdleForRetirement(ctx, target) {
		return errBusy
	}
	verb := "unarchive"
	if archive {
		verb = "archive"
	}
	call, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	if err := exec.CommandContext(call, "codex", verb, target).Run(); err != nil {
		return fmt.Errorf("codex %s: %w", verb, err)
	}
	return nil
}

func saveChatRetirements(path string, state chatRetirementState) error {
	return savePrivateJSON(path, state)
}
func savePrivateJSON(path string, state any) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, "."+filepath.Base(path)+"-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	err = json.NewEncoder(f).Encode(state)
	if err == nil {
		err = f.Sync()
	}
	if err = errors.Join(err, f.Close()); err != nil {
		return err
	}
	return os.Rename(f.Name(), path)
}
