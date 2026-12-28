package offsite

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/strictjson"
)

// batchHealthFile sits beside the batch configuration. It is a file of its own
// so an earlier release, which refuses settings it does not know, still copies.
const batchHealthFile = "offsite-health.json"

// batchHealth says where each destination's status for the controller goes.
type batchHealth struct {
	Version       int                 `json:"version"`
	MaxAgeSeconds int64               `json:"max_age_seconds"`
	Reports       []batchHealthReport `json:"reports"`
	configs       []string
}

type batchHealthReport struct {
	Config string `json:"config"`
	Label  string `json:"label"`
	File   string `json:"file"`
}

// loadBatchHealth returns nil without the file. Reporting never decides whether
// the copies are made, so a wrong file is logged and the batch goes on.
func loadBatchHealth(b BatchConfig) *batchHealth {
	path := filepath.Join(filepath.Dir(b.configPath), batchHealthFile)
	if _, err := os.Lstat(path); errors.Is(err, os.ErrNotExist) {
		return nil
	}
	var h batchHealth
	raw, err := privateRead(path, 16<<10)
	if err != nil || strictjson.Decode(raw, &h) != nil || h.Version != 1 || len(h.Reports) == 0 {
		slog.Error("Offsite status settings are invalid; the controller will not hear about this batch")
		return nil
	}
	h.configs = b.Configs
	for _, report := range h.Reports {
		if !slices.Contains(b.Configs, report.Config) {
			slog.Error("Offsite status settings name a destination outside the batch")
		}
	}
	return &h
}

// forBatch filters unsafe reporting outputs before any destination starts.
// A report must not create a file in another destination's private ledger
// or spool, or the shared batch workspace. Invalid reporting never refuses
// the backup itself; other reports remain available.
func (h *batchHealth) forBatch(b BatchConfig, configs []Config) *batchHealth {
	if h == nil {
		return nil
	}
	filtered := *h
	filtered.Reports = nil
	for _, report := range h.Reports {
		conflict := pathsOverlap(report.File, b.StateDir)
		for _, c := range configs {
			conflict = conflict || pathsOverlap(report.File, c.StateDir)
		}
		if conflict {
			slog.Error("Offsite status output overlaps private batch or destination state; skipping report")
			continue
		}
		filtered.Reports = append(filtered.Reports, report)
	}
	return &filtered
}

// report writes one destination's status, also when the batch was cancelled.
func (h *batchHealth) report(ctx context.Context, destination int) {
	if h == nil {
		return
	}
	at := slices.IndexFunc(h.Reports, func(r batchHealthReport) bool { return r.Config == h.configs[destination] })
	if at < 0 {
		return
	}
	target := h.Reports[at]
	if _, err := ReadStatusAndWriteHealth(context.WithoutCancel(ctx), target.Config, target.File, target.Label, time.Duration(h.MaxAgeSeconds)*time.Second); err != nil {
		slog.Error("Offsite status could not be written", "destination", destination, "error", err)
	}
}
