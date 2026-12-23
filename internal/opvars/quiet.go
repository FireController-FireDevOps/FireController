package opvars

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/core"
	"github.com/FireController-FireDevOps/FireController/internal/settingsmodel"
)

// QuietEnd returns when the current or latest quiet time ends, or zero when
// there has been none. Wakes and phone alerts are held while it is ahead.
func QuietEnd(ctx context.Context, tx *sql.Tx) (time.Time, error) {
	detail, err := ReadSetting(ctx, tx, "", settingsmodel.QuietUntil)
	if err != nil || detail.Value == "" {
		return time.Time{}, err
	}
	end, err := time.Parse(time.RFC3339, detail.Value)
	if err != nil {
		return time.Time{}, unavailable()
	}
	return end, nil
}

// quietValue turns a requested quiet time into the end time to store. A reset
// stores the present, so a sender still knows how long it was held.
func quietValue(ctx context.Context, tx *sql.Tx, value *string, now time.Time) (*string, error) {
	end := now
	if value == nil || *value == "" {
		current, err := QuietEnd(ctx, tx)
		if err != nil {
			return nil, err
		}
		if !current.After(now) {
			if current.IsZero() {
				return nil, nil
			}
			end = current
		}
	} else if length, err := time.ParseDuration(*value); err == nil {
		end = now.Add(length)
	} else if end, err = time.Parse(time.RFC3339, *value); err != nil || !end.After(now) || end.After(now.Add(settingsmodel.QuietMax)) {
		return nil, core.Fail("validation_failed", "Quiet time must end within the next 72 hours.", 400)
	}
	stored := end.UTC().Format(time.RFC3339)
	return &stored, nil
}

// authorizeQuiet lets a signed-in person who manages the operations home
// project, the same person who sees platform faults everywhere, switch quiet
// time on and off.
func authorizeQuiet(ctx context.Context, tx *sql.Tx, scope core.Scope) error {
	var home string
	err := tx.QueryRowContext(ctx, `SELECT operations_home_project_id FROM instance_health_settings WHERE id=1`).Scan(&home)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	return core.CheckProjectAdministrator(ctx, tx, home, scope.PrincipalID, "")
}
