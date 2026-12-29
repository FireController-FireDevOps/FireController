package offsite

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/backuphealth"
	"github.com/FireController-FireDevOps/FireController/internal/core"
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
	fallbacks     []batchHealthReport
}

type batchHealthReport struct {
	Config string `json:"config"`
	Label  string `json:"label"`
	File   string `json:"file"`
}

// loadBatchHealth returns nil without the file. Reporting never decides whether
// the copies are made, so a wrong file is logged and the batch goes on.
func loadBatchHealth(b BatchConfig) *batchHealth {
	b.Configs = slices.Clone(b.Configs)
	var h *batchHealth
	if err := healthSlots.run(context.Background(), healthTimeout, func(context.Context) error {
		h = readBatchHealth(b)
		return nil
	}); err != nil {
		slog.Error("Offsite status settings unavailable", "error", err)
		return nil
	}
	return h
}

func readBatchHealth(b BatchConfig) *batchHealth {
	path := filepath.Join(filepath.Dir(b.configPath), batchHealthFile)
	if _, err := os.Lstat(path); errors.Is(err, os.ErrNotExist) {
		return nil
	}
	var h batchHealth
	raw, err := privateRead(path, 16<<10)
	if err != nil || strictjson.Decode(raw, &h) != nil || h.Version != 1 || len(h.Reports) == 0 ||
		h.MaxAgeSeconds < int64(time.Minute/time.Second) || h.MaxAgeSeconds > int64(30*24*time.Hour/time.Second) {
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
	mutable, inputs := batchPaths(b, configs)
	reserved := append(mutable, inputs...)
	reserved = append(reserved, b.PhaseLease)
	if b.configPath != "" {
		reserved = append(reserved, filepath.Join(filepath.Dir(b.configPath), batchHealthFile))
	}
	filtered := *h
	filtered.Reports = nil
	filtered.fallbacks = nil
	reports := slices.Clone(h.Reports)
	members := slices.Clone(b.Configs)
	source := configs[0].SourceRoot
	err := healthSlots.run(context.Background(), healthTimeout, func(ctx context.Context) error {
		// Reserve every primary before considering alternates. A duplicate
		// must not take the only available path of another destination.
		primaryCount := len(reports)
		for i := 0; i < len(reports); i++ {
			report := reports[i]
			if err := ctx.Err(); err != nil {
				return err
			}
			// A report that cannot be written must not reserve its
			// destination or output against a later usable entry.
			if !backuphealth.ValidLabel(report.Label) {
				slog.Error("Offsite status label is invalid; skipping report")
				continue
			}
			if i < primaryCount && slices.ContainsFunc(filtered.Reports, func(r batchHealthReport) bool { return r.Config == report.Config }) {
				// On Windows inherited permissions can allow file creation
				// but deny the later rename of the staged file.
				if runtime.GOOS == "windows" {
					reports = append(reports, report)
				}
				continue
			}
			if !absolute(report.File) || !slices.Contains(members, report.Config) ||
				sourcePathOverlaps(source, report.File) ||
				slices.ContainsFunc(reserved, func(path string) bool { return pathsOverlap(report.File, path) }) {
				slog.Error("Offsite status output conflicts with batch paths or another report; skipping report")
				continue
			}
			// A missing report still needs a usable parent directory.
			if err := backuphealth.CheckMirrorOutput(report.File); err != nil {
				slog.Error("Offsite status output is unavailable or invalid; skipping report")
				continue
			}
			if i < primaryCount {
				filtered.Reports = append(filtered.Reports, report)
			} else {
				filtered.fallbacks = append(filtered.fallbacks, report)
			}
			reserved = append(reserved, report.File)
		}
		return nil
	})
	if err != nil {
		slog.Error("Offsite status output checks unavailable", "error", err)
		return nil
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
	maxAge := time.Duration(h.MaxAgeSeconds) * time.Second
	err := writeBatchHealth(ctx, target.File, func(writeCtx context.Context) error {
		publish := func(report batchHealthReport) error {
			_, err := ReadStatusAndWriteHealth(writeCtx, report.Config, report.File, report.Label, maxAge)
			return err
		}
		err := publish(target)
		for _, alternate := range h.fallbacks {
			if alternate.Config != target.Config {
				continue
			}
			var diagnostic *core.Error
			if writeCtx.Err() != nil || !errors.As(err, &diagnostic) || diagnostic.Code != "offsite_health_unavailable" {
				break
			}
			// Use the same worker and deadline, retaining exclusive use of
			// the alternate output even when its rename outlives the wait.
			err = withHealthOutput(alternate.File, func() error { return publish(alternate) })
		}
		return err
	})
	if err != nil {
		slog.Error("Offsite status could not be written", "destination", destination, "error", err)
	}
}

// Retain exclusive use of each report path until even a stalled rename
// returns. Another destination can still report through its own path.
var activeHealthWrites sync.Map

func writeBatchHealth(ctx context.Context, path string, write func(context.Context) error) error {
	return healthSlots.run(ctx, healthTimeout, func(writeCtx context.Context) error {
		return withHealthOutput(path, func() error { return write(writeCtx) })
	})
}

func withHealthOutput(path string, write func() error) error {
	// The report may not exist yet and its inode changes on rename.
	// Resolve ancestor aliases inside the bounded I/O worker.
	key := filepath.Join(resolvePrefix(filepath.Dir(path)), filepath.Base(path))
	if runtime.GOOS == "windows" {
		key = strings.ToLower(key)
	}
	if _, busy := activeHealthWrites.LoadOrStore(key, struct{}{}); busy {
		return failure("offsite_health_unavailable")
	}
	defer activeHealthWrites.Delete(key)
	return write()
}

// A filesystem call can outlive its deadline. Stop waiting without giving a
// stalled mount an unlimited number of workers across batches. Each worker
// keeps its slot until the underlying I/O returns.
type healthIO chan struct{}

const healthTimeout = 2 * time.Second

var healthSlots = make(healthIO, 8)

func (slots healthIO) run(parent context.Context, timeout time.Duration, work func(context.Context) error) error {
	select {
	case slots <- struct{}{}:
	default:
		return failure("offsite_health_unavailable")
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(parent), timeout)
	defer cancel()
	done := make(chan error, 1)
	go func() {
		err := work(ctx)
		<-slots
		done <- err
	}()
	select {
	case err := <-done:
		return err
	case <-ctx.Done():
		return ctx.Err()
	}
}
