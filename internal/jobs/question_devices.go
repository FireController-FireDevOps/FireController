package jobs

import (
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"net/http"

	"github.com/FireController-FireDevOps/FireController/internal/apiroutes"
	"github.com/FireController-FireDevOps/FireController/internal/core"
)

const maxUserDevices = 10

type questionDevice struct {
	ID string `json:"id"`
	// Endpoint lets the browser recognise its own entry.
	Endpoint string `json:"endpoint"`
	Silent   bool   `json:"silent"`
	// FailedAt is when the last notification could not be sent.
	FailedAt  string `json:"failed_at"`
	CreatedAt string `json:"created_at"`
}

type questionDeviceList struct {
	// Key is what a browser needs to accept this instance's notifications.
	Key     string           `json:"key"`
	Devices []questionDevice `json:"devices"`
}

type questionDeviceRequest struct {
	Endpoint string `json:"endpoint"`
	P256DH   string `json:"p256dh"`
	Auth     string `json:"auth"`
	Silent   bool   `json:"silent"`
}

// actingUser is the signed-in person, made here when this is the first thing they
// do. Call it only after requireUserSession.
func actingUser(ctx context.Context, tx *sql.Tx, scope core.Scope) (questionUser, error) {
	id, name, err := core.EnsureLoginUser(ctx, tx, scope.PrincipalID)
	return questionUser{ID: id, Name: name}, err
}

func listQuestionDevices(store *core.Store) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		scope, err := apiroutes.Authorize(store, r)
		if err == nil {
			err = requireUserSession(scope)
		}
		if err == nil {
			_, err = core.QueryKeys(r, "invalid_query")
		}
		if err != nil {
			core.WriteError(w, err)
			return
		}
		out := questionDeviceList{Devices: []questionDevice{}}
		key, err := store.PushKey()
		if err == nil {
			var public []byte
			public, err = key.PublicKey.Bytes()
			out.Key = base64.RawURLEncoding.EncodeToString(public)
		}
		if err == nil {
			err = store.Read(r.Context(), scope, func(ctx context.Context, tx *sql.Tx) error {
				rows, err := tx.QueryContext(ctx, `SELECT d.id,d.endpoint,d.silent,d.failed_at,d.created_at FROM user_devices d JOIN user_logins l ON l.user_id=d.user_id JOIN credentials c ON c.principal_id=d.principal_id WHERE l.principal_id=? AND c.revoked=0 ORDER BY d.created_at,d.id`, scope.PrincipalID)
				if err != nil {
					return err
				}
				defer rows.Close()
				for rows.Next() {
					var device questionDevice
					if err := rows.Scan(&device.ID, &device.Endpoint, &device.Silent, &device.FailedAt, &device.CreatedAt); err != nil {
						return err
					}
					out.Devices = append(out.Devices, device)
				}
				return rows.Err()
			})
		}
		if err != nil {
			core.WriteError(w, err)
			return
		}
		core.WriteJSON(w, http.StatusOK, out)
	}
}

// saveQuestionDevice adds the browser it is called from, or changes whether
// that browser buzzes.
func saveQuestionDevice(store *core.Store) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var req questionDeviceRequest
		scope, key, ok := questionMutation(store, w, r, &req)
		if !ok {
			return
		}
		if err := requireUserSession(scope); err != nil {
			core.WriteError(w, err)
			return
		}
		scope.WorkerID = ""
		if _, _, err := pushKeys(req.P256DH, req.Auth); err != nil || !validPushEndpoint(req.Endpoint) {
			core.WriteError(w, core.Fail("unsupported_device", "This browser can't show questions as notifications. On an iPhone, open the site from its Home Screen icon.", http.StatusBadRequest))
			return
		}
		// A browser write always has this server's exact origin.
		origin := r.Header.Get("Origin")
		result, err := store.Mutate(r.Context(), scope, core.Mutation{Operation: "projects.question_device", Target: scope.ProjectID, Key: key, Request: req}, func(ctx context.Context, tx *sql.Tx) (any, error) {
			user, err := actingUser(ctx, tx, scope)
			if err != nil {
				return nil, err
			}
			// Devices of a revoked login get nothing, so they don't count.
			if _, err := tx.ExecContext(ctx, `DELETE FROM user_devices WHERE user_id=? AND principal_id IN (SELECT principal_id FROM credentials WHERE revoked=1)`, user.ID); err != nil {
				return nil, err
			}
			var others int
			if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM user_devices WHERE user_id=? AND endpoint<>?`, user.ID, req.Endpoint).Scan(&others); err != nil {
				return nil, err
			}
			if others >= maxUserDevices {
				return nil, core.Fail("too_many_devices", "Ten devices already show your questions. Turn one off first.", http.StatusConflict)
			}
			device := questionDevice{ID: core.NewID("device"), Endpoint: req.Endpoint, Silent: req.Silent, CreatedAt: timestamp()}
			err = tx.QueryRowContext(ctx, `INSERT INTO user_devices(id,user_id,principal_id,endpoint,public_key,auth_secret,origin,silent,created_at) VALUES(?,?,?,?,?,?,?,?,?)
				ON CONFLICT(endpoint) DO UPDATE SET user_id=excluded.user_id,principal_id=excluded.principal_id,public_key=excluded.public_key,auth_secret=excluded.auth_secret,origin=excluded.origin,silent=excluded.silent
				RETURNING id,failed_at,created_at`, device.ID, user.ID, scope.PrincipalID, req.Endpoint, req.P256DH, req.Auth, origin, req.Silent, device.CreatedAt).Scan(&device.ID, &device.FailedAt, &device.CreatedAt)
			return device, err
		})
		if err != nil {
			core.WriteError(w, err)
			return
		}
		core.WriteJSON(w, http.StatusOK, json.RawMessage(result))
	}
}

func removeQuestionDevice(store *core.Store) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var req struct{}
		scope, key, ok := questionMutation(store, w, r, &req)
		if !ok {
			return
		}
		if err := requireUserSession(scope); err != nil {
			core.WriteError(w, err)
			return
		}
		scope.WorkerID = ""
		id := r.PathValue("device_id")
		result, err := store.Mutate(r.Context(), scope, core.Mutation{Operation: "projects.question_device_remove", Target: id, Key: key, Request: req}, func(ctx context.Context, tx *sql.Tx) (any, error) {
			user, err := actingUser(ctx, tx, scope)
			if err != nil {
				return nil, err
			}
			_, err = tx.ExecContext(ctx, `DELETE FROM user_devices WHERE id=? AND user_id=?`, id, user.ID)
			return map[string]string{"id": id, "outcome": "removed"}, err
		})
		if err != nil {
			core.WriteError(w, err)
			return
		}
		core.WriteJSON(w, http.StatusOK, json.RawMessage(result))
	}
}
