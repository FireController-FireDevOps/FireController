package clientupdate

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

const trialTimeout = 60 * time.Second

// tryRelease runs the new programs from where they were unpacked, before
// anything selects them: fc answers and reaches the service, fcmcp completes an
// MCP handshake, and where the wake helper is installed the new one accepts
// this machine's configuration.
func (i Installation) tryRelease(ctx context.Context, directory, revision string, binding *Binding) error {
	ctx, cancel := context.WithTimeout(ctx, trialTimeout)
	defer cancel()
	program := func(name string) string { return filepath.Join(directory, "bin", name) }
	var version struct {
		SourceRevision string `json:"source_revision"`
	}
	if err := trialJSON(ctx, &version, program("fc"), "version"); err != nil {
		return fmt.Errorf("the new fc did not start: %w", err)
	}
	if version.SourceRevision != revision {
		return errors.New("the new fc reports another revision")
	}
	if binding != nil {
		var doctor struct {
			Verified bool `json:"verified"`
		}
		if err := trialJSON(ctx, &doctor, program("fc"), append(binding.arguments(), "doctor")...); err != nil {
			return fmt.Errorf("the new fc could not use the service: %w", err)
		}
		if !doctor.Verified {
			return errors.New("the new fc could not verify its binding")
		}
		if err := tryHandshake(ctx, program("fcmcp"), binding.arguments()); err != nil {
			return fmt.Errorf("the new fcmcp did not complete an MCP handshake: %w", err)
		}
	}
	if i.HelperRevision() != "" {
		var helper struct {
			SourceRevision string `json:"source_revision"`
		}
		if err := trialJSON(ctx, &helper, program("fc-wake"), "-verify"); err != nil {
			return fmt.Errorf("the new fc-wake rejected this machine's configuration: %w", err)
		}
		if helper.SourceRevision != revision {
			return errors.New("the new fc-wake reports another revision")
		}
	}
	return nil
}

func trialCommand(ctx context.Context, program string, args ...string) *exec.Cmd {
	command := exec.CommandContext(ctx, program, args...)
	command.WaitDelay = 2 * time.Second
	// The trial selects its own profile and must not start another update.
	for _, entry := range os.Environ() {
		if !strings.HasPrefix(entry, "FC_PROFILE=") {
			command.Env = append(command.Env, entry)
		}
	}
	return command
}

func trialJSON(ctx context.Context, value any, program string, args ...string) error {
	command := trialCommand(ctx, program, args...)
	var problem strings.Builder
	command.Stderr = &problem
	output, err := command.Output()
	if err != nil {
		return trialFailure(ctx, err, problem.String())
	}
	if json.Unmarshal(output, value) != nil {
		return errors.New("unreadable output")
	}
	return nil
}

func trialFailure(ctx context.Context, err error, output string) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if output = strings.TrimSpace(output); len(output) > 200 {
		output = output[len(output)-200:]
	}
	if output == "" {
		return err
	}
	return fmt.Errorf("%w: %s", err, output)
}

func tryHandshake(ctx context.Context, program string, args []string) error {
	command := trialCommand(ctx, program, args...)
	input, err := command.StdinPipe()
	if err != nil {
		return err
	}
	output, err := command.StdoutPipe()
	if err != nil {
		return err
	}
	var problem strings.Builder
	command.Stderr = &problem
	if err := command.Start(); err != nil {
		return err
	}
	_, writeErr := input.Write([]byte(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"firecontroller-client-update","version":"1"}}}` + "\n"))
	// A child inheriting stdout must not keep the trial blocked after timeout.
	stop := context.AfterFunc(ctx, func() { _ = output.Close() })
	line, readErr := bufio.NewReader(output).ReadBytes('\n')
	stop()
	_ = input.Close()
	waitErr := command.Wait()
	var reply struct {
		JSONRPC string          `json:"jsonrpc"`
		ID      int             `json:"id"`
		Error   json.RawMessage `json:"error"`
		Result  struct {
			ProtocolVersion string                     `json:"protocolVersion"`
			Capabilities    map[string]json.RawMessage `json:"capabilities"`
			ServerInfo      struct {
				Name string `json:"name"`
			} `json:"serverInfo"`
		} `json:"result"`
	}
	if writeErr == nil && readErr == nil && waitErr == nil && ctx.Err() == nil &&
		json.Unmarshal(line, &reply) == nil && reply.JSONRPC == "2.0" && reply.ID == 1 && reply.Error == nil &&
		reply.Result.ProtocolVersion != "" && reply.Result.Capabilities != nil && reply.Result.ServerInfo.Name != "" {
		return nil
	}
	return trialFailure(ctx, errors.Join(errors.New("no successful initialize reply"), writeErr, readErr, waitErr), problem.String())
}
