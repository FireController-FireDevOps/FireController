package main

import (
	"context"
	"crypto/rand"
	"errors"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/client"
	"github.com/FireController-FireDevOps/FireController/internal/workerspawn"
)

type launchFinisher interface {
	FinishWorkerLaunch(context.Context, string, string, workerspawn.Finish) error
}

type workerLaunchService interface {
	launchFinisher
	NextWorkerLaunch(context.Context, string) (string, error)
	ClaimWorkerLaunch(context.Context, string, string, string) (workerspawn.Claim, error)
}

func followWorkerLaunches(ctx context.Context, host, project, checkout string, service workerLaunchService) {
	missingRoute := false
	for ctx.Err() == nil {
		id, err := service.NextWorkerLaunch(ctx, host)
		if ctx.Err() != nil {
			return
		}
		var failure *client.Error
		if errors.As(err, &failure) && failure.Status == http.StatusNotFound && failure.Code == "unsupported_operation" {
			if !missingRoute {
				log.Print("WARNING: FireController worker launch route unavailable; retrying every 5 minutes")
				missingRoute = true
			}
			if !hostWakeWait(ctx, 5*time.Minute) {
				return
			}
			continue
		}
		if err == nil {
			missingRoute = false
			if id != "" {
				err = deliverWorkerLaunch(ctx, service, host, id, project, checkout, startWorkerChat)
			}
		}
		if err != nil && ctx.Err() == nil {
			log.Printf("worker launch %s: %s", id, describe(err))
			if !hostWakeWait(ctx, 5*time.Second) {
				return
			}
		}
	}
}

func deliverWorkerLaunch(ctx context.Context, service workerLaunchService, host, id, project, checkout string, start func(context.Context, launchRequest) (launchedChat, error)) error {
	if err := activity.RLock(ctx); err != nil {
		return err
	}
	defer activity.RUnlock()
	key := rand.Text()
	claim, err := service.ClaimWorkerLaunch(ctx, id, host, key)
	if outcomeUnknown(err) && ctx.Err() == nil {
		claim, err = service.ClaimWorkerLaunch(ctx, id, host, key)
	}
	if err != nil || claim.Launch == nil {
		return err
	}
	launch := claim.Launch
	result := workerspawn.Finish{Host: host, Claim: key}
	switch {
	case checkout == "":
		result.Reason = workerspawn.ProjectCheckoutMissing
		log.Printf("worker launch %s: configure %s in the wake helper config", id, projectCheckoutSetting(project))
	case !checkoutDirectoryAvailable(checkout):
		result.Reason = "directory_unavailable"
		log.Printf("worker launch %s: checkout at %s is unavailable", id, projectCheckoutSetting(project))
	default:
		runCtx, cancel := context.WithTimeout(ctx, 60*time.Second)
		chat, err := start(runCtx, launchRequest{
			Kind: launch.Kind, Permission: launch.PermissionMode, Directory: checkout,
			Model: launch.Model, Effort: launch.Effort, Name: launch.Name, Message: launch.Message,
		})
		cancel()
		recordStarted(&result, chat)
		if errors.Is(err, errLaunchSettings) {
			result.Reason = workerspawn.SettingsMismatch
			log.Printf("worker launch %s: %s", id, err)
		} else if err != nil || result.ChatID == "" {
			result.Reason = "launch_unconfirmed"
			// Launcher output can contain private prompt text.
			log.Printf("worker launch %s: %s could not confirm its first turn", id, launch.Kind)
		}
	}
	return finishLaunch(ctx, service, id, result)
}

func finishLaunch(ctx context.Context, service launchFinisher, id string, result workerspawn.Finish) error {
	// The helper may be stopping after the external operation was attempted.
	// Give it a finite opportunity to record that outcome.
	recordCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 12*time.Second)
	defer cancel()
	finishKey := rand.Text()
	err := service.FinishWorkerLaunch(recordCtx, id, finishKey, result)
	if outcomeUnknown(err) && recordCtx.Err() == nil {
		err = service.FinishWorkerLaunch(recordCtx, id, finishKey, result)
	}
	return err
}

// recordStarted keeps what the runtime reported, dropping values the service
// would refuse so the outcome itself is still recorded.
func recordStarted(result *workerspawn.Finish, chat launchedChat) {
	if workerspawn.ValidChatID(chat.ID) {
		result.ChatID = chat.ID
	}
	if workerspawn.StartedSettings(chat.Model, chat.Effort) {
		result.StartedModel, result.StartedEffort = chat.Model, chat.Effort
	}
}

func outcomeUnknown(err error) bool {
	var failure *client.Error
	return errors.As(err, &failure) && failure.OutcomeUnknown
}

func checkoutDirectoryAvailable(dir string) bool {
	if !filepath.IsAbs(dir) || filepath.Clean(dir) != dir || dir == string(filepath.Separator) {
		return false
	}
	resolved, err := filepath.EvalSymlinks(dir)
	if err != nil || resolved != dir {
		return false
	}
	info, err := os.Stat(dir)
	return err == nil && info.IsDir()
}
