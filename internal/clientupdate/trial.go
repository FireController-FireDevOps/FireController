package clientupdate

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/strictjson"
)

const (
	trialTimeout     = 60 * time.Second
	trialOutputLimit = 1 << 20
)

var errTrialOutputLimit = errors.New("trial output exceeds the 1 MiB limit")

// trialCapture bounds each output stream and cancels the command at the first
// byte beyond the limit. Run/Wait still reaps the candidate and joins copying.
type trialCapture struct {
	buffer   bytes.Buffer
	cancel   context.CancelFunc
	exceeded bool
}

func (c *trialCapture) Write(p []byte) (int, error) {
	remaining := trialOutputLimit - c.buffer.Len()
	n, _ := c.buffer.Write(p[:min(len(p), remaining)])
	if n != len(p) {
		c.exceeded = true
		c.cancel()
		return n, errTrialOutputLimit
	}
	return n, nil
}

// tryRelease runs the new programs from where they were unpacked, before
// anything selects them: fc answers and reaches the service, fcmcp completes an
// MCP handshake, and where the wake helper is installed the new one
// passes its read-only local verification. The legacy single-project helper
// has no discoverable profile selection: its launcher-supplied profile is
// checked on startup; the later multi-profile helper also checks its discoverable
// wake configuration here.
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
	command.Env = []string{}
	for _, entry := range os.Environ() {
		if !strings.HasPrefix(entry, "FC_PROFILE=") {
			command.Env = append(command.Env, entry)
		}
	}
	return command
}

func trialJSON(ctx context.Context, value any, program string, args ...string) error {
	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	command := trialCommand(runCtx, program, args...)
	output, problem := trialCapture{cancel: cancel}, trialCapture{cancel: cancel}
	command.Stdout, command.Stderr = &output, &problem
	err := command.Run()
	if output.exceeded || problem.exceeded {
		return trialFailure(ctx, errTrialOutputLimit, "")
	}
	if err != nil || ctx.Err() != nil {
		return trialFailure(ctx, err, problem.buffer.String())
	}
	if json.Unmarshal(output.buffer.Bytes(), value) != nil {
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

// startTrialHandshake owns both ends of each pipe until Start succeeds.
// Unlike Cmd.StdinPipe/StdoutPipe, this also permits releasing the child end
// when a subsequent pipe allocation fails before Start can clean anything up.
func startTrialHandshake(command *exec.Cmd, pipe func() (*os.File, *os.File, error)) (*os.File, *os.File, error) {
	childInput, input, err := pipe()
	if err != nil {
		return nil, nil, err
	}
	defer childInput.Close()
	output, childOutput, err := pipe()
	if err != nil {
		_ = input.Close()
		return nil, nil, err
	}
	defer childOutput.Close()
	command.Stdin, command.Stdout = childInput, childOutput
	if err := command.Start(); err != nil {
		_ = input.Close()
		_ = output.Close()
		return nil, nil, err
	}
	return input, output, nil
}

func tryHandshake(ctx context.Context, program string, args []string) error {
	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	command := trialCommand(runCtx, program, args...)
	problem := trialCapture{cancel: cancel}
	command.Stderr = &problem
	input, output, err := startTrialHandshake(command, os.Pipe)
	if err != nil {
		return err
	}
	closeOutput := sync.OnceFunc(func() { _ = output.Close() })
	defer closeOutput()
	// A child inheriting stdout must not keep the trial blocked after timeout.
	stop := context.AfterFunc(runCtx, closeOutput)
	defer stop()
	reader := bufio.NewReaderSize(output, trialOutputLimit)
	send := func(message string) error {
		_, err := fmt.Fprintln(input, message)
		return err
	}
	read := func(id int, result any) error {
		line, err := reader.ReadSlice('\n')
		if errors.Is(err, bufio.ErrBufferFull) {
			return errTrialOutputLimit
		}
		if err != nil {
			return err
		}
		var reply struct {
			JSONRPC string          `json:"jsonrpc"`
			ID      int             `json:"id"`
			Error   json.RawMessage `json:"error"`
			Result  json.RawMessage `json:"result"`
		}
		if strictjson.Validate(line) != nil || json.Unmarshal(line, &reply) != nil ||
			reply.JSONRPC != "2.0" || reply.ID != id || reply.Error != nil ||
			json.Unmarshal(reply.Result, result) != nil {
			return errors.New("unreadable MCP reply")
		}
		return nil
	}
	exchange := func() error {
		if err := send(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"firecontroller-client-update","version":"1"}}}`); err != nil {
			return err
		}
		var initialized struct {
			ProtocolVersion string                     `json:"protocolVersion"`
			Capabilities    map[string]json.RawMessage `json:"capabilities"`
			ServerInfo      struct {
				Name string `json:"name"`
			} `json:"serverInfo"`
		}
		if err := read(1, &initialized); err != nil {
			return err
		}
		if !trialLegacyProtocol(initialized.ProtocolVersion) || initialized.Capabilities == nil || initialized.ServerInfo.Name == "" {
			return errors.New("invalid initialize negotiation")
		}
		if err := send(`{"jsonrpc":"2.0","method":"notifications/initialized"}`); err != nil {
			return err
		}
		if err := send(`{"jsonrpc":"2.0","id":2,"method":"ping"}`); err != nil {
			return err
		}
		var pong map[string]json.RawMessage
		if err := read(2, &pong); err != nil {
			return err
		}
		if pong == nil {
			return errors.New("invalid ping result")
		}
		return nil
	}
	exchangeErr := exchange()
	if exchangeErr != nil {
		// No successful lifecycle proof: stop the candidate immediately rather
		// than leave an uncooperative process alive until the trial deadline.
		cancel()
		closeOutput()
	}
	_ = input.Close()
	waitErr := command.Wait()
	if errors.Is(exchangeErr, errTrialOutputLimit) || problem.exceeded {
		return trialFailure(ctx, errTrialOutputLimit, "")
	}
	if exchangeErr == nil && waitErr == nil && ctx.Err() == nil {
		return nil
	}
	return trialFailure(ctx, errors.Join(errors.New("no successful MCP handshake"), exchangeErr, waitErr), problem.buffer.String())
}

// The installed SDK supports legacy initialize negotiation through 2025-11-25.
// 2026-07-28 instead requires server/discover; this trial intentionally uses the
// legacy connection protocol and must not accept a different handshake family.
func trialLegacyProtocol(version string) bool {
	switch version {
	case "2024-11-05", "2025-03-26", "2025-06-18", "2025-11-25":
		return true
	default:
		return false
	}
}
