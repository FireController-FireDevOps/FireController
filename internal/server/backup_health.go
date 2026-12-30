package server

import (
	"context"
	"database/sql"
	"flag"
	"net/http"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/apiroutes"
	"github.com/FireController-FireDevOps/FireController/internal/backuphealth"
	"github.com/FireController-FireDevOps/FireController/internal/core"
)

// WithBackupHealthFiles selects only operator-published redacted projections.
// It never grants the daemon access to offsite configuration or credentials.
func WithBackupHealthFiles(paths []string) Option {
	return func(a *api) {
		a.backupHealthFiles, a.backupMirrorReads = append([]string(nil), paths...), backuphealth.NewReads(backuphealth.ReadMirror)
	}
}

// BackupHealthReader projects retained managed status inside an authorized SQL
// snapshot. Keeping this injected avoids giving the server backup ownership.
type BackupHealthReader func(context.Context, *sql.Tx) (backuphealth.LocalRecord, error)

func WithBackupHealthReader(reader BackupHealthReader) Option {
	return func(a *api) { a.backupHealthReader = reader }
}

// WithBackupRestoreProofFile selects the existing redacted, read-only host
// receipt, never an archive or restore operation.
func WithBackupRestoreProofFile(path string) Option {
	return func(a *api) {
		a.backupRestoreProofFile, a.backupProofReads = path, backuphealth.NewReads(backuphealth.ReadRestoreProof)
	}
}

// BackupHealthFiles is a bounded repeatable daemon flag. Missing files remain a
// reportable unknown; flag validation never opens an operator file.
type BackupHealthFiles []string

var _ flag.Value = (*BackupHealthFiles)(nil)

func (v *BackupHealthFiles) String() string { return "" }
func (v *BackupHealthFiles) Set(path string) error {
	next := append(append([]string(nil), *v...), path)
	if err := backuphealth.ValidateFiles(next); err != nil {
		return err
	}
	*v = next
	return nil
}

func (a *api) backupHealth(w http.ResponseWriter, r *http.Request) {
	if _, err := core.QueryKeys(r, "validation_failed"); err != nil {
		core.WriteError(w, err)
		return
	}
	scope, err := apiroutes.Authorize(a.store, r)
	if err != nil {
		core.WriteError(w, err)
		return
	}
	now := time.Now().UTC()
	result := backuphealth.Snapshot{Version: 1, CheckedAt: now.Format(time.RFC3339Nano), Local: backuphealth.Row{State: "unknown", Reason: "status_unavailable"}, Offsite: []backuphealth.Row{}}
	if err := a.store.Read(r.Context(), scope, func(ctx context.Context, tx *sql.Tx) error {
		if a.backupHealthReader != nil {
			status, err := a.backupHealthReader(ctx, tx)
			if err == nil {
				result.Local = backuphealth.Local(status, a.store.InstanceID(), now)
			}
		}
		return nil
	}); err != nil {
		core.WriteError(w, err)
		return
	}
	// Every file starts at once and shares one budget, so a stalled disk shows
	// as an unavailable report instead of a page that never loads.
	readCtx, cancel := context.WithTimeout(r.Context(), backuphealth.ReadBudget)
	defer cancel()
	var proofRead *backuphealth.Read[backuphealth.RestoreProof]
	if path := a.backupRestoreProofFile; path != "" && backuphealth.ValidateFiles([]string{path}) == nil {
		proofRead = a.backupProofReads.Start(path)
	}
	if backuphealth.ValidateFiles(a.backupHealthFiles) != nil {
		result.Offsite = append(result.Offsite, backuphealth.Unknown())
	} else {
		reads := make([]*backuphealth.Read[backuphealth.Mirror], 0, len(a.backupHealthFiles))
		for _, path := range a.backupHealthFiles {
			reads = append(reads, a.backupMirrorReads.Start(path))
		}
		for _, read := range reads {
			mirror, err := read.Wait(readCtx)
			if err != nil {
				result.Offsite = append(result.Offsite, backuphealth.Unknown())
				continue
			}
			result.Offsite = append(result.Offsite, backuphealth.Transfer(mirror, a.store.InstanceID(), now))
		}
	}
	// Authorization and project locking have already passed. Never expose the
	// raw receipt or inspect a caller-selected path.
	restore := backuphealth.Restore(backuphealth.RestoreProof{}, a.store.InstanceID(), now)
	if proofRead != nil {
		if proof, err := proofRead.Wait(readCtx); err == nil {
			restore = backuphealth.Restore(proof, a.store.InstanceID(), now)
		}
	}
	result.Restore = &restore
	core.WriteJSON(w, http.StatusOK, result)
}
