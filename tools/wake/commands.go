package main

import (
	"context"
	"errors"
	"log"
	"os/exec"
	"strings"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/client"
)

const (
	commandCheck  = time.Minute
	commandLookup = 30 * time.Second
	// A server without the command routes is asked again this often.
	commandUnsupported = 5 * time.Minute
)

type commandService interface {
	CommandWaits(context.Context, string, string) (client.CommandWaitPage, error)
	ReportCommandEnded(context.Context, string, string, string, *int) error
}

// watchCommands looks up the commands that sleeping workers of this machine wait
// for, and reports the ones that ended. It keeps no state: what is still waited
// for is on the server, and how it ended is with the machine's command runner,
// so a restart of either loses nothing.
func watchCommands(ctx context.Context, config *Config, service commandService) {
	logged := map[string]bool{}
	for ctx.Err() == nil {
		wait := commandCheck
		if err := checkCommands(ctx, config, service, logged); err != nil && ctx.Err() == nil {
			var ce *client.Error
			if errors.As(err, &ce) && (ce.Status == 403 || ce.Status == 404) {
				wait = commandUnsupported
			}
			if text := describe(err); !logged[text] {
				logged[text] = true
				log.Printf("command waits: %s", text)
			}
		}
		if !hostWakeWait(ctx, wait) {
			return
		}
	}
}

func checkCommands(ctx context.Context, config *Config, service commandService, logged map[string]bool) error {
	after := ""
	var failures []error
	for {
		call, cancel := context.WithTimeout(ctx, 15*time.Second)
		page, err := service.CommandWaits(call, config.Host, after)
		cancel()
		if err != nil {
			return errors.Join(append(failures, err)...)
		}
		for _, item := range page.Items {
			var exit *int
			if len(config.CommandStatus) != 0 {
				status, ended, err := lookUpCommand(ctx, config, item.CommandID)
				if err != nil {
					// Not known now. It is tried again, and the wait has a time limit.
					if !logged[item.BlockerID] {
						logged[item.BlockerID] = true
						log.Printf("command waits: could not look up %s: %v", item.CommandID, err)
					}
					continue
				}
				if !ended {
					continue
				}
				exit = &status
			}
			call, cancel := context.WithTimeout(ctx, 15*time.Second)
			// The server ignores a wait that is gone, so repeating is safe.
			err := service.ReportCommandEnded(call, "command-ended:"+item.BlockerID, config.Host, item.BlockerID, exit)
			cancel()
			if err != nil {
				failures = append(failures, err)
			}
		}
		if page.NextAfter == "" {
			return errors.Join(failures...)
		}
		after = page.NextAfter
	}
}

// lookUpCommand runs the configured lookup without a shell. Its output stays on
// this machine.
func lookUpCommand(ctx context.Context, config *Config, id string) (status int, ended bool, err error) {
	ctx, cancel := context.WithTimeout(ctx, commandLookup)
	defer cancel()
	args := make([]string, 0, len(config.CommandStatus)-1)
	for _, arg := range config.CommandStatus[1:] {
		args = append(args, strings.ReplaceAll(arg, "{id}", id))
	}
	command := wakeCommand(ctx, config.CommandStatus[0], args...)
	err = command.Run()
	if ctx.Err() != nil {
		return 0, false, ctx.Err()
	}
	var failed *exec.ExitError
	if errors.As(err, &failed) {
		if !failed.Exited() {
			return 0, false, err // the lookup itself was killed
		}
		return failed.ExitCode(), failed.ExitCode() != config.CommandUnfinished, nil
	}
	return 0, err == nil, err
}

// A descendant may inherit stdout or stderr. Bound the wait for those
// descriptors once the command exits or the caller cancels.
func wakeCommand(ctx context.Context, name string, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.WaitDelay = 5 * time.Second
	return cmd
}
