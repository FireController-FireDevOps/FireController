package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"time"
)

const claudeRefresh = 15 * time.Minute

// One timer for this machine, never one per project. A usage-only command
// must not spend tokens, even when the CLI changes after an upgrade.
func watchClaudeUsage(ctx context.Context, home string) {
	if !defaultClaudeHome(home) {
		return
	}
	stop := filepath.Join(filepath.Dir(claudeUsagePath(home)), "claude-usage-stopped")
	for ctx.Err() == nil {
		if _, err := os.Lstat(stop); !os.IsNotExist(err) {
			return
		}
		if refreshClaude(ctx, home, time.Now()) {
			log.Print("Claude usage refresh stopped: /usage reported model use, a charge, or more than 1 MiB of output. Check Claude Code before removing claude-usage-stopped.")
			if err := savePrivateJSON(stop, true); err != nil {
				log.Print("Could not save the Claude usage stop marker. Disable claude_usage in the wake settings before restarting.")
			}
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(claudeRefresh):
		}
	}
}

func refreshClaude(parent context.Context, home string, now time.Time) bool {
	ctx, cancel := context.WithTimeout(parent, 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "claude", "-p", "/usage", "--output-format", "stream-json", "--verbose")
	cmd.Dir = home
	cmd.WaitDelay = 2 * time.Second
	// No stdin, inherited console output or raw report on disk.
	var out claudeOutput
	cmd.Stdout = &out
	err := cmd.Run()
	if out.overflow {
		// A later event could contain a charge. Never retry a truncated report.
		return true
	}
	five, week, spent := claudeReport(bytes.NewReader(out.buffer.Bytes()))
	if err == nil && ctx.Err() == nil && !spent {
		storeClaude(home, now, five, week, "", 0)
	}
	return spent
}

type claudeOutput struct {
	buffer   bytes.Buffer
	overflow bool
}

func (b *claudeOutput) Write(p []byte) (int, error) {
	if len(p) > (1<<20)-b.buffer.Len() {
		b.overflow = true
		return 0, io.ErrShortWrite
	}
	return b.buffer.Write(p)
}

type claudeTokens struct {
	Input   int64 `json:"input_tokens"`
	Output  int64 `json:"output_tokens"`
	Cached  int64 `json:"cache_read_input_tokens"`
	Created int64 `json:"cache_creation_input_tokens"`
}

type claudeModel struct {
	Input   int64 `json:"inputTokens"`
	Output  int64 `json:"outputTokens"`
	Cached  int64 `json:"cacheReadInputTokens"`
	Created int64 `json:"cacheCreationInputTokens"`
}

// Read the whole stream. The structured assistant report precedes the final
// result, which tells us whether this really was a free command.
func claudeReport(input io.Reader) (five, week *claudeLimit, spent bool) {
	decoder := json.NewDecoder(input)
	ok, malformed := false, false
	for {
		var event struct {
			Type    string                 `json:"type"`
			Subtype string                 `json:"subtype"`
			IsError bool                   `json:"is_error"`
			Usage   *claudeTokens          `json:"usage"`
			Cost    *float64               `json:"total_cost_usd"`
			Models  map[string]claudeModel `json:"modelUsage"`
			Message struct {
				Usage claudeTokens `json:"usage"`
			} `json:"message"`
			Report *struct {
				Session struct {
					Cost   float64                `json:"total_cost_usd"`
					Models map[string]claudeModel `json:"model_usage"`
				} `json:"session"`
				RateLimits json.RawMessage `json:"rate_limits"`
			} `json:"usage_report"`
		}
		var raw json.RawMessage
		err := decoder.Decode(&raw)
		if err == io.EOF && ok && !malformed {
			return five, week, false
		}
		if err != nil {
			return nil, nil, false
		}
		// A field type mismatch invalidates the reading. Still inspect the
		// decoded charges and every subsequent event before allowing a retry.
		if json.Unmarshal(raw, &event) != nil {
			malformed = true
		}
		if event.Usage != nil && *event.Usage != (claudeTokens{}) || event.Message.Usage != (claudeTokens{}) || event.Cost != nil && *event.Cost != 0 || spentClaudeTokens(event.Models) {
			return nil, nil, true
		}
		if event.Type == "result" {
			ok = event.Subtype == "success" && !event.IsError && event.Usage != nil && event.Cost != nil
		}
		if event.Report != nil && (event.Report.Session.Cost != 0 || spentClaudeTokens(event.Report.Session.Models)) {
			return nil, nil, true
		}
		if malformed || event.Type != "assistant" || event.Report == nil {
			continue
		}
		// Decode presentation fields separately. Malformed limits must never
		// obscure accounting data later in the command output.
		var limits struct {
			Limits []struct {
				Kind    string     `json:"kind"`
				Percent *float64   `json:"percent"`
				Reset   *time.Time `json:"resets_at"`
			} `json:"limits"`
		}
		if json.Unmarshal(event.Report.RateLimits, &limits) != nil {
			five, week = nil, nil
			continue
		}
		for _, row := range limits.Limits {
			if row.Reset == nil {
				continue
			}
			switch row.Kind {
			case "session":
				five = &claudeLimit{Used: row.Percent, Reset: row.Reset.Unix()}
			case "weekly_all":
				week = &claudeLimit{Used: row.Percent, Reset: row.Reset.Unix()}
			}
		}
	}
}

func spentClaudeTokens(models map[string]claudeModel) bool {
	for _, m := range models {
		if m != (claudeModel{}) {
			return true
		}
	}
	return false
}
