package instancehealth

import (
	"context"
	"database/sql"
	"net/http"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/apiroutes"
	"github.com/FireController-FireDevOps/FireController/internal/backuphealth"
	"github.com/FireController-FireDevOps/FireController/internal/core"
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
		scope, err := apiroutes.Authorize(store, r)
		if err != nil {
			core.WriteError(w, err)
			return
		}
		var local *backuphealth.LocalRecord
		err = store.Read(r.Context(), scope, func(ctx context.Context, tx *sql.Tx) error {
			if _, err := visible(ctx, store, tx, scope, true); err != nil {
				return err
			}
			if monitor != nil && monitor.config.LocalBackup != nil {
				if row, err := monitor.config.LocalBackup(ctx, tx); err == nil {
					local = &row
				}
			}
			return nil
		})
		if err != nil {
			core.WriteError(w, err)
			return
		}
		var offsite []*backuphealth.Mirror
		if monitor != nil {
			files := monitor.config.OffsiteFiles
			if backuphealth.ValidateFiles(files) != nil {
				offsite = append(offsite, nil)
			} else {
				for _, file := range files {
					report, err := backuphealth.ReadMirror(file)
					if err != nil {
						offsite = append(offsite, nil)
					} else {
						offsite = append(offsite, &report)
					}
				}
			}
		}
		var proof *backuphealth.RestoreProof
		if restore != nil {
			if retained, err := restore(); err == nil {
				proof = &retained
			}
		}

		// Every projection and the reported status timestamp use the same
		// post-read clock, including reports published during this read.
		clock := time.Now
		if monitor != nil {
			clock = monitor.config.Now
		}
		now, instance := clock().UTC(), store.InstanceID()
		out := backuphealth.StatusView{
			Version: 1, CheckedAt: now.Format(time.RFC3339Nano),
			Local:   backuphealth.Row{State: "unknown", Reason: "status_unavailable"},
			Offsite: make([]backuphealth.TransferStatus, 0, len(offsite)),
			Restore: backuphealth.Row{State: "unknown", Reason: "restore_proof_unavailable"},
		}
		if local != nil {
			out.Local = backuphealth.Local(*local, instance, now)
		}
		for _, report := range offsite {
			if report == nil {
				out.Offsite = append(out.Offsite, backuphealth.TransferStatus{Row: backuphealth.Unknown()})
			} else {
				out.Offsite = append(out.Offsite, backuphealth.Transfer(*report, instance, now))
			}
		}
		if proof != nil {
			out.Restore = backuphealth.Restore(*proof, instance, now)
		}
		w.Header().Set("Cache-Control", "no-store")
		core.WriteJSON(w, http.StatusOK, out)
	})
}
