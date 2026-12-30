package main

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"slices"
	"syscall"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/computers"
)

// Read only the documented status-line input. No session launch, profile
// discovery, network call or output, including on an unsupported payload.
func claudeStatusLine(home string) {
	if !defaultClaudeHome(home) {
		return // this machine's display follows the default login only
	}
	observeClaude(home, os.Stdin, time.Now())
}

func defaultClaudeHome(home string) bool {
	config := os.Getenv("CLAUDE_CONFIG_DIR")
	return home != "" && (config == "" || filepath.Clean(config) == filepath.Join(home, ".claude"))
}

type claudeLimit struct {
	Used  *float64 `json:"used_percentage"`
	Reset int64    `json:"resets_at"`
}

type claudeStatus struct {
	Session string `json:"session_id"`
	Cost    struct {
		APIMillis int64 `json:"total_api_duration_ms"`
	} `json:"cost"`
	Limits struct {
		FiveHour *claudeLimit `json:"five_hour"`
		SevenDay *claudeLimit `json:"seven_day"`
	} `json:"rate_limits"`
}

// A redraw, even in a different tab, must not make an idle reading newer.
// Keep the most recent response per session only on this PC. A hash, never
// the actual session ID, identifies redraws from the same session.
type claudeState struct {
	Latest computers.ClaudeUsage `json:"latest"`
	Seen   []claudeResponse      `json:"seen"`
}
type claudeResponse struct {
	Key       string `json:"key"`
	APIMillis int64  `json:"api_ms"`
	Until     int64  `json:"until,omitempty"`
}

func claudeUsagePath(home string) string {
	return filepath.Join(home, ".local", "state", "fc-wake", "claude-usage.json")
}

var errCorruptClaudeCache = errors.New("invalid Claude reading cache")

func readClaudeState(path string) (claudeState, error) {
	var state claudeState
	file, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return state, err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0077 != 0 {
		return state, os.ErrInvalid
	}
	data, err := io.ReadAll(io.LimitReader(file, 32769))
	if err != nil {
		return state, err
	}
	// Only replace invalid cache data from a readable private regular file.
	if len(data) > 32768 || json.Unmarshal(data, &state) != nil || !state.Latest.Valid() {
		return claudeState{}, errCorruptClaudeCache
	}
	return state, nil
}

func lastClaudeUsage(home string, now time.Time) *computers.ClaudeUsage {
	state, err := readClaudeState(claudeUsagePath(home))
	if err != nil {
		return nil
	}
	return state.Latest.Unexpired(now)
}

func observeClaude(home string, input io.Reader, now time.Time) {
	var line claudeStatus
	const limit = 1 << 20
	data, err := io.ReadAll(io.LimitReader(input, limit+1))
	if err != nil || len(data) > limit || json.Unmarshal(data, &line) != nil || line.Session == "" || line.Cost.APIMillis <= 0 {
		return
	}
	storeClaude(home, now, line.Limits.FiveHour, line.Limits.SevenDay, line.Session, line.Cost.APIMillis)
}

func storeClaude(home string, now time.Time, five, week *claudeLimit, session string, apiMillis int64) {
	sample := computers.ClaudeUsage{Sampled: now.Unix()}
	add := func(w *claudeLimit, minutes int64) {
		if w == nil || w.Used == nil || w.Reset <= sample.Sampled || *w.Used < 0 || *w.Used > 100 {
			return
		}
		left := math.Round((100-*w.Used)*100) / 100
		sample.Windows = append(sample.Windows, computers.ClaudeWindow{Minutes: minutes, Left: left, Reset: w.Reset})
	}
	add(five, 300)
	add(week, 10080)
	if !sample.Valid() {
		return
	}

	// Multiple terminals can update at once. Drop a contended reading
	// without delaying the status line. Readers see one whole snapshot.
	path := claudeUsagePath(home)
	if os.MkdirAll(filepath.Dir(path), 0700) != nil {
		return
	}
	dir, err := os.Open(filepath.Dir(path))
	if err != nil {
		return
	}
	defer dir.Close()
	if syscall.Flock(int(dir.Fd()), syscall.LOCK_EX|syscall.LOCK_NB) != nil {
		return
	}
	state, err := readClaudeState(path)
	if err != nil && !errors.Is(err, os.ErrNotExist) && !errors.Is(err, errCorruptClaudeCache) {
		return
	}
	// Keep a newer reading, unless the clock has gone back since: readers
	// ignore one from the future, so it must not block new ones.
	if state.Latest.Sampled > sample.Sampled && state.Latest.Sampled <= sample.Sampled+computers.ClockSkew {
		return
	}
	if session != "" {
		key := fmt.Sprintf("%x", sha256.Sum256([]byte(session)))
		if i := slices.IndexFunc(state.Seen, func(r claudeResponse) bool { return r.Key == key }); i >= 0 {
			if apiMillis <= state.Seen[i].APIMillis {
				return
			}
			state.Seen = slices.Delete(state.Seen, i, i+1)
		}
		state.Seen = slices.DeleteFunc(state.Seen, func(r claudeResponse) bool { return r.Until > 0 && r.Until <= sample.Sampled })
		// Hold a new reading rather than evict a still valid redraw marker.
		if len(state.Seen) >= 200 {
			return
		}
		var until int64
		for _, w := range sample.Windows {
			until = max(until, w.Reset)
		}
		state.Seen = append(state.Seen, claudeResponse{Key: key, APIMillis: apiMillis, Until: until})
	}
	state.Latest = sample
	_ = savePrivateJSON(path, state)
}
