package main

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/client"
	"github.com/FireController-FireDevOps/FireController/internal/profile"
	"github.com/FireController-FireDevOps/FireController/internal/workerspawn"
)

type LaunchModels struct {
	Sol   string `json:"sol"`
	Astra string `json:"astra"`
}

func (m LaunchModels) resolve(role, override, effort string) (model, warning string, err error) {
	switch role {
	case "sol":
		model = m.Sol
	case "astra":
		model = m.Astra
	default:
		return "", "", errors.New("select -model-role sol or astra")
	}
	switch effort {
	case "low", "medium", "high", "xhigh", "max", "ultra":
	case "persistent":
		if role == "astra" {
			break
		}
		fallthrough
	default:
		return "", "", errors.New("set an effort supported by the chosen model role")
	}
	if !workerspawn.Token(model, 128) || strings.HasPrefix(model, "-") {
		return "", "", errors.New("configure the current version for this role in launch_models")
	}
	if override != "" {
		if !workerspawn.Token(override, 128) || strings.HasPrefix(override, "-") {
			return "", "", errors.New("invalid explicit model version")
		}
		if override != model {
			warning = fmt.Sprintf("explicit model %q differs from configured current %q", override, model)
		}
		model = override
	}
	return model, warning, nil
}

func registeredLaunchMessage(project, id string, assignment workerspawn.Assignment, model, effort string) string {
	text := fmt.Sprintf(`FireController launch: worker %s, project %s (assignment verified by FireController).
Wake target: registered for this chat by the launcher. Do not register it again.
Resolved model: %s. Reasoning effort: %s.
Use the existing FireController connector with project %q and as_worker %q. Verify the exact identity with doctor. If it verifies, no local profile or wake setup is required.
Record startup for launch %s with worker_startup_receipt. If that is refused, stop before reading or acting on the job. Only after a successful receipt read the assigned job %s and confirm its worker and revision still match the authorized assignment (revision %d) before acting.`, assignment.WorkerID, project, model, effort, project, assignment.WorkerID, id, assignment.JobID, assignment.Revision)

	return text
}

type registrationLaunchService interface {
	ClaimExistingWorkerLaunch(context.Context, string, string, workerspawn.ExistingLaunch) (workerspawn.Assignment, error)
	RegisterWorkerLaunchWake(context.Context, string, string, workerspawn.WakeRegistration, workerspawn.Assignment, string) (client.WakeLocation, error)
	FinishWorkerLaunch(context.Context, string, string, workerspawn.Finish) error
}

func launchRegisteredCodex(ctx context.Context, svc registrationLaunchService, project, host, id, dir, model, effort string, expected workerspawn.Assignment, start func(context.Context, launchRequest) (launchedChat, error)) (string, error) {
	claimKey := rand.Text()
	request := workerspawn.ExistingLaunch{Host: host, Assignment: expected}
	assignment, err := svc.ClaimExistingWorkerLaunch(ctx, id, claimKey, request)
	if outcomeUnknown(err) && ctx.Err() == nil {
		assignment, err = svc.ClaimExistingWorkerLaunch(ctx, id, claimKey, request)
	}
	if err != nil {
		return "", err
	}
	result := workerspawn.Finish{Host: host, Claim: claimKey, Reason: "launch_unconfirmed"}
	var chat launchedChat
	if assignment != expected || !assignment.Valid() {
		err = errors.New("this launcher requires the verified Codex assignment protocol; no chat was started")
	} else {
		message := registeredLaunchMessage(project, id, assignment, model, effort)
		chat, err = start(ctx, launchRequest{Kind: "codex", Directory: dir, Name: "FireController " + assignment.WorkerID, Model: model, Effort: effort, Message: message,
			Register: func(chat string) error {
				req := workerspawn.WakeRegistration{Host: host, Claim: claimKey, ChatID: chat, ExpectedJobRevision: assignment.Revision}
				key := rand.Text()
				_, err := svc.RegisterWorkerLaunchWake(ctx, id, key, req, assignment, "codex")
				if outcomeUnknown(err) && ctx.Err() == nil {
					_, err = svc.RegisterWorkerLaunchWake(ctx, id, key, req, assignment, "codex")
				}
				return err
			}})
		recordStarted(&result, chat)
		if errors.Is(err, errLaunchSettings) {
			result.Reason = workerspawn.SettingsMismatch
		}
		if err == nil && result.ChatID != "" {
			result.Reason = ""
		}
	}
	recordCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 12*time.Second)
	defer cancel()
	finishKey := rand.Text()
	finished := svc.FinishWorkerLaunch(recordCtx, id, finishKey, result)
	if outcomeUnknown(finished) && recordCtx.Err() == nil {
		finished = svc.FinishWorkerLaunch(recordCtx, id, finishKey, result)
	}
	return chat.ID, errors.Join(err, finished)
}

func registeredLaunch(ctx context.Context, config *Config, project string, assignment workerspawn.Assignment, role, override, effort string) (string, error) {
	if !assignment.Valid() {
		return "", errors.New("supply the exact active job, worker and job revision")
	}
	id := "worker_launch_" + strings.ToLower(rand.Text())
	dir := config.ProjectCheckouts[project]
	if !checkoutDirectoryAvailable(dir) {
		return "", fmt.Errorf("configure an available checkout at %s", projectCheckoutSetting(project))
	}
	model, warning, err := config.LaunchModels.resolve(role, override, effort)
	if err != nil {
		return "", err
	}
	if warning != "" {
		fmt.Fprintln(os.Stderr, "WARNING:", warning)
	}
	// Listing is read-only, and avoids consuming a claim for a stale or
	// unsupported central selection. thread/start will attest the pair again.
	rpc, err := dialAppServer(ctx, codexControlSocket())
	if err != nil {
		return "", err
	}
	catalogErr := verifyLaunchCatalog(rpc, model, role, effort, override != "")
	rpc.Close()
	if catalogErr != nil {
		return "", catalogErr
	}
	for _, source := range config.hostWakeSources {
		binding, problem := profile.LoadBinding(source.file, source.name)
		if problem != nil {
			continue
		}
		c, err := client.New(ctx, binding)
		if err != nil {
			continue
		}
		projects, err := listHostWakeProjects(ctx, c)
		if err == nil {
			for _, found := range projects {
				if found.Handle != project {
					continue
				}
				pc, err := c.ForProject(found.ID)
				if err != nil {
					c.Close()
					return "", err
				}
				chat, err := launchRegisteredCodex(ctx, pc, found.ID, config.Host, id, dir, model, effort, assignment, startWorkerChat)
				pc.Close()
				c.Close()
				return chat, err
			}
		}
		c.Close()
	}
	return "", errors.New("no existing authorized host launcher for this project")
}

func verifyLaunchCatalog(rpc *appServerRPC, model, role, effort string, override bool) error {
	cursor := ""
	seen := map[string]bool{}
	for range 16 {
		params := map[string]any{"limit": 50, "includeHidden": override}
		if cursor != "" {
			params["cursor"] = cursor
		}
		var page struct {
			Data []struct {
				Model   string `json:"model"`
				Upgrade string `json:"upgrade"`
				Hidden  bool   `json:"hidden"`
				Efforts []struct {
					ReasoningEffort string `json:"reasoningEffort"`
				} `json:"supportedReasoningEfforts"`
			} `json:"data"`
			NextCursor string `json:"nextCursor"`
		}
		if err := rpc.call("model/list", params, &page); err != nil {
			return err
		}
		for _, row := range page.Data {
			if row.Model != model || row.Hidden && !override {
				continue
			}
			if !override && row.Upgrade != model && strings.HasSuffix(strings.ToLower(row.Upgrade), "-"+role) {
				return fmt.Errorf("configured %s model is superseded by %q in this app-server; update launch_models or choose a deliberate override", role, row.Upgrade)
			}
			for _, level := range row.Efforts {
				if level.ReasoningEffort == effort {
					return nil
				}
			}
			return fmt.Errorf("configured model %q does not list requested effort %q", model, effort)
		}
		cursor = page.NextCursor
		if cursor == "" || len(cursor) > 4096 || seen[cursor] {
			break
		}
		seen[cursor] = true
	}
	return fmt.Errorf("configured model %q was not found in this app-server catalog", model)
}
