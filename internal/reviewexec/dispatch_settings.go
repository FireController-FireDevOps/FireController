package reviewexec

import (
	"context"
	"database/sql"
	"errors"

	"github.com/FireController-FireDevOps/FireController/internal/core"
	"github.com/FireController-FireDevOps/FireController/internal/opvars"
	"github.com/FireController-FireDevOps/FireController/internal/settingsmodel"
)

const DispatchHeldReason = "review_dispatch_held"

func requireReviewDispatch(ctx context.Context, tx *sql.Tx, project, channel string) error {
	var key string
	switch channel {
	case "cli":
		key = settingsmodel.CLIDispatch
	case "hosted":
		key = settingsmodel.HostedDispatch
	default:
		return invalid()
	}
	setting, err := opvars.ReadSetting(ctx, tx, project, key)
	var refusal *core.Error
	collision := errors.As(err, &refusal) && refusal.Code == "setting_key_collision"
	if err != nil && !collision {
		return err
	}
	if collision || setting.Value == settingsmodel.Hold {
		return &core.Error{
			Code: DispatchHeldReason, Status: 409, Message: "Dispatch is held for this review channel.",
			Details: map[string]string{"key": key},
		}
	}
	return nil
}

// VerifyReviewDispatch opens a fresh snapshot at the provider boundary, after
// slower source, workspace and evidence checks have finished.
func (e *Engine) VerifyReviewDispatch(ctx context.Context, project, channel string) error {
	return e.readAdmission(ctx, func(ctx context.Context, tx *sql.Tx) error {
		return requireReviewDispatch(ctx, tx, project, channel)
	})
}

func dispatchHeld(err error) bool {
	var refusal *core.Error
	return errors.As(err, &refusal) && refusal.Code == DispatchHeldReason
}
