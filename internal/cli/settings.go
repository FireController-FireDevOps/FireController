package cli

import (
	"context"
	"encoding/json"
	"io"
	"math"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/FireController-FireDevOps/FireController/internal/client"
	"github.com/FireController-FireDevOps/FireController/internal/settingsmodel"
)

type settingsInvocation struct {
	operation, name, value, key string
	scope                       string
	expected                    *int64
	page                        client.PageOptions
}

func (in *settingsInvocation) write() bool {
	return in.operation == "set" || in.operation == "reset"
}

func parseSettings(operation string, args []string) (*settingsInvocation, bool) {
	in := &settingsInvocation{operation: operation, scope: "instance"}
	positions := 1
	allowed := map[string]bool{}
	switch operation {
	case "list":
		positions = 0
	case "get":
	case "set":
		positions = 2
		allowed["--project"], allowed["--expect-revision"], allowed["--key"] = true, true, true
	case "reset":
		allowed["--project"], allowed["--expect-revision"], allowed["--key"] = true, true, true
	case "history":
		allowed["--project"], allowed["--limit"], allowed["--cursor"] = true, true, true
	default:
		return nil, false
	}
	values := map[string]string{}
	var positional []string
	for i := 0; i < len(args); i++ {
		// Recognize declared options unless an end-of-options marker makes
		// the remaining arguments literal (including flag-shaped values).
		if args[i] == "--" {
			positional = append(positional, args[i+1:]...)
			break
		}
		flag, value, assigned := strings.Cut(args[i], "=")
		if !allowed[flag] {
			positional = append(positional, args[i])
			continue
		}
		if _, exists := values[flag]; exists {
			return nil, false
		}
		if flag == "--project" {
			if assigned {
				return nil, false
			}
			values[flag] = "true"
			continue
		}
		if !assigned {
			i++
			if i >= len(args) {
				return nil, false
			}
			value = args[i]
		}
		if value == "" || !utf8.ValidString(value) || strings.IndexFunc(value, unicode.IsControl) >= 0 {
			return nil, false
		}
		values[flag] = value
	}
	if len(positional) != positions {
		return nil, false
	}
	if positions > 0 {
		in.name = positional[0]
	}
	if positions == 2 {
		in.value = positional[1]
	}
	if _, ok := values["--project"]; ok {
		in.scope = "project"
	}
	if v, ok := values["--expect-revision"]; ok {
		n, err := strconv.ParseInt(v, 10, 64)
		if err != nil || n < 0 || n == math.MaxInt64 {
			return nil, false
		}
		in.expected = &n
	}
	if v, ok := values["--key"]; ok {
		if !validMutationKey(v) {
			return nil, false
		}
		in.key = v
	}
	in.page.Limit = 25
	if v, ok := values["--limit"]; ok {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 || n > 100 {
			return nil, false
		}
		in.page.Limit = n
	}
	if v, ok := values["--cursor"]; ok {
		if len(v) > 4096 || v != strings.TrimSpace(v) {
			return nil, false
		}
		in.page.Cursor = v
	}
	if operation != "list" {
		desc, ok := settingsmodel.Lookup(in.name)
		if !ok || operation == "set" && !desc.ValidValue(in.value) ||
			(in.write() || operation == "history") && !desc.ValidScope(in.scope) ||
			in.write() && (in.expected == nil || in.key == "") {
			return nil, false
		}
	}
	return in, true
}

func executeSettings(ctx, parent context.Context, c *client.Client, in *settingsInvocation, stdout, stderr io.Writer) int {
	var value any
	var err error
	switch in.operation {
	case "list":
		value, err = c.Settings(ctx)
	case "get":
		value, err = c.Setting(ctx, in.name)
	case "history":
		value, err = c.SettingHistory(ctx, in.name, in.scope, in.page)
	case "set":
		value, err = c.SetSetting(ctx, in.key, in.name, settingsmodel.SetRequest{Scope: in.scope, Value: in.value, ExpectedRevision: in.expected})
	case "reset":
		value, err = c.ResetSetting(ctx, in.key, in.name, settingsmodel.ResetRequest{Scope: in.scope, ExpectedRevision: in.expected})
	}
	if err != nil {
		return reportClientError(stderr, err, parent)
	}
	if !in.write() {
		return emit(stdout, stderr, value)
	}
	raw, err := json.Marshal(value)
	if err == nil {
		raw = append(raw, '\n')
		var n int
		n, err = stdout.Write(raw)
		if err == nil && n != len(raw) {
			err = io.ErrShortWrite
		}
	}
	if err != nil {
		return reportDetails(stderr, ExitConfig, diagnostic{Code: "output_failed", Message: "The setting receipt could not be written.", Action: "Recover by retrying the exact key, request and bound instance.", OutcomeUnknown: true})
	}
	return ExitSuccess
}
