package instancehealth

import (
	"context"
	"database/sql"
	"net/http"
	"time"

	"github.com/benhook1013/FireController/internal/apiroutes"
	"github.com/benhook1013/FireController/internal/backuphealth"
	"github.com/benhook1013/FireController/internal/core"
)

// RegisterBackupHealth mounts the status-only operations-home projection.
// The optional reader must supply an already retained receipt, never initiate
// a restore. A caller with no configured receipt should pass nil.
func RegisterBackupHealth(mux apiroutes.Registrar, store *core.Store, monitor *Monitor, restore func() (backuphealth.RestoreProof, error)) {
	apiroutes.Client(mux).HandleFunc("GET /api/v1/projects/{project_id}/health/backups", func(w http.ResponseWriter, r *http.Request) {
		if _, err := core.QueryKeys(r, "validation_failed"); err != nil {
			core.WriteError(w, err)
			return
		}
		scope, err := store.Scope(r, "read")
		if err != nil {
			core.WriteError(w, err)
			return
		}
		now := time.Now().UTC()
		if monitor != nil {
			now = monitor.config.Now().UTC()
		}
		out := backuphealth.StatusView{
			Version: 1, CheckedAt: now.Format(time.RFC3339Nano),
			Local:   backuphealth.Row{State: "unknown", Reason: "status_unavailable"},
			Offsite: []backuphealth.TransferStatus{},
			Restore: backuphealth.Row{State: "unknown", Reason: "restore_proof_unavailable"},
		}
		err = store.Read(r.Context(), scope, func(ctx context.Context, tx *sql.Tx) error {
			if _, err := visible(ctx, store, tx, scope, true); err != nil {
				return err
			}
			if monitor != nil && monitor.config.LocalBackup != nil {
				if row, err := monitor.config.LocalBackup(ctx, tx); err == nil {
					out.Local = backuphealth.Local(row, store.InstanceID(), now)
				}
			}
			return nil
		})
		if err != nil {
			core.WriteError(w, err)
			return
		}
		if monitor != nil {
			files := monitor.config.OffsiteFiles
			if backuphealth.ValidateFiles(files) != nil {
				out.Offsite = append(out.Offsite, backuphealth.TransferStatus{Row: backuphealth.Unknown()})
			} else {
				for _, file := range files {
					report, err := backuphealth.ReadMirror(file)
					if err != nil {
						out.Offsite = append(out.Offsite, backuphealth.TransferStatus{Row: backuphealth.Unknown()})
					} else {
						out.Offsite = append(out.Offsite, backuphealth.Transfer(report, store.InstanceID(), now))
					}
				}
			}
		}
		if restore != nil {
			if proof, err := restore(); err == nil {
				out.Restore = backuphealth.Restore(proof, store.InstanceID(), now)
			}
		}
		w.Header().Set("Cache-Control", "no-store")
		core.WriteJSON(w, http.StatusOK, out)
	})
}
