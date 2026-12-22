package reviewexec

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"strconv"
	"strings"

	"github.com/FireController-FireDevOps/FireController/internal/core"
	"github.com/FireController-FireDevOps/FireController/internal/opvars"
	"github.com/FireController-FireDevOps/FireController/internal/reviewtiers"
	"github.com/FireController-FireDevOps/FireController/internal/settingsmodel"
)

// SettingStores serves the project review settings the registry keeps in
// the revisioned execution, scheduling and policy records. Running review
// work pins those records by revision, so one setting change is one new
// record revision and nothing else holds a copy.
func (e *Engine) SettingStores() []opvars.Store {
	return []opvars.Store{
		{Name: settingsmodel.StoreExecution, Read: readExecutionSetting, Write: e.writeExecutionSetting},
		{Name: settingsmodel.StoreSchedule, Read: readSchedulingSetting, Write: e.writeSchedulingSetting, After: e.wakeScheduling, Reassert: true},
		{Name: settingsmodel.StorePolicy, Read: readPolicySetting, Write: writePolicySetting},
		{Name: settingsmodel.StoreAutoEnroll, Read: readAutoEnrollSetting, Write: e.writeAutoEnrollSetting, After: e.wakeAutoEnroll, Notice: e.autoEnrollNotice},
	}
}

func hasCode(err error, code string) bool {
	var failure *core.Error
	return errors.As(err, &failure) && failure.Code == code
}

func onOff(on bool) string {
	if on {
		return settingsmodel.On
	}
	return settingsmodel.Off
}

func channelList(value string) []string {
	out := []string{}
	for part := range strings.SplitSeq(value, ",") {
		if part = strings.TrimSpace(part); part != "" {
			out = append(out, part)
		}
	}
	return out
}

func settingRequired(name string) error {
	return core.Fail("validation_failed", name+" has no default to reset to; set a value instead.", 400)
}

func readExecutionSetting(ctx context.Context, tx *sql.Tx, project, key string) (string, bool, int64, error) {
	c, revision, err := readConfiguration(ctx, tx, project)
	if hasCode(err, "reviews_unconfigured") {
		return "", false, 0, nil
	}
	if err != nil {
		return "", false, 0, err
	}
	switch key {
	case settingsmodel.ReviewPaused:
		return onOff(c.Paused), c.Paused, revision, nil
	case settingsmodel.ReviewMode:
		return c.Mode, true, revision, nil
	case settingsmodel.ReviewQueueSort:
		return queueSortMode(c), c.QueueSortMode != "", revision, nil
	case settingsmodel.ReviewChannels:
		return strings.Join(c.Channels, ","), true, revision, nil
	}
	return "", false, revision, invalid()
}

func (e *Engine) writeExecutionSetting(ctx context.Context, tx *sql.Tx, scope core.Scope, key string, value *string, expected int64) (int64, error) {
	previous, revision, err := readConfiguration(ctx, tx, scope.ProjectID)
	if hasCode(err, "reviews_unconfigured") {
		return 0, core.Fail("reviews_unconfigured", "Set up review execution for this project first with review_execution_configure.", 409)
	}
	if err != nil {
		return 0, err
	}
	c := previous
	c.Queue, c.Channels = slices.Clone(previous.Queue), slices.Clone(previous.Channels)
	switch key {
	case settingsmodel.ReviewPaused:
		c.Paused = value != nil && *value == settingsmodel.On
	case settingsmodel.ReviewMode:
		c.Mode = "independent"
		if value != nil {
			c.Mode = *value
		}
	case settingsmodel.ReviewQueueSort:
		if !e.queueSortingWrites {
			return 0, core.Fail("queue_sorting_upgrade_required", "Queue sorting changes require compatible backup and rollback readers.", 409)
		}
		c.QueueSortMode = ""
		if value != nil {
			c.QueueSortMode = *value
		}
	case settingsmodel.ReviewChannels:
		if value == nil {
			return 0, settingRequired("Review channels")
		}
		c.Channels = channelList(*value)
	default:
		return 0, invalid()
	}
	c.ExpectedRevision = &expected
	if err := e.validateConfiguration(c); err != nil {
		return 0, err
	}
	receipt, err := e.persistConfiguration(ctx, tx, scope, previous, c, revision, 0, nil)
	return receipt.Revision, err
}

func readSchedulingSetting(ctx context.Context, tx *sql.Tx, project, key string) (string, bool, int64, error) {
	s, err := readScheduling(ctx, tx, project)
	if err != nil {
		return "", false, 0, err
	}
	on := s.AutomaticHosted
	if key == settingsmodel.AutomaticCLI {
		on = s.AutomaticCLI
	}
	return onOff(on), on, s.Revision, nil
}

func (e *Engine) writeSchedulingSetting(ctx context.Context, tx *sql.Tx, scope core.Scope, key string, value *string, expected int64) (int64, error) {
	old, err := readScheduling(ctx, tx, scope.ProjectID)
	if err != nil {
		return 0, err
	}
	on := value != nil && *value == settingsmodel.On
	input := SchedulingRequest{ExpectedRevision: &expected, AutomaticHosted: &old.AutomaticHosted}
	if key == settingsmodel.AutomaticCLI {
		input.AutomaticCLI = &on
	} else {
		input.AutomaticHosted = &on
	}
	receipt, err := configureSchedulingTx(ctx, tx, e.store, scope, input)
	return receipt.Revision, err
}

func readPolicySetting(ctx context.Context, tx *sql.Tx, project, key string) (string, bool, int64, error) {
	record, err := readPolicy(ctx, tx, project)
	if hasCode(err, "reviews_policy_unconfigured") {
		return "", false, 0, nil
	}
	if err != nil {
		return "", false, 0, err
	}
	p := record.Policy
	switch key {
	case settingsmodel.RequiredChannels:
		return strings.Join(p.RequiredChannels, ","), true, record.Revision, nil
	case settingsmodel.MaxReviewFiles:
		return strconv.FormatInt(p.MaxReviewFiles, 10), p.MaxReviewFiles != 0, record.Revision, nil
	case settingsmodel.BlockOnIncoming:
		return onOff(p.BlockReviewsOnIncomingFindings), p.BlockReviewsOnIncomingFindings, record.Revision, nil
	case settingsmodel.RoundDefaults:
		if p.RoundDefaults == nil {
			return "", false, record.Revision, nil
		}
		return encoded(p.RoundDefaults), true, record.Revision, nil
	case settingsmodel.RoundSizeTiers:
		tiers, err := readRevisionTiers(ctx, tx, record)
		if err != nil || tiers == nil {
			return "", false, record.Revision, err
		}
		return encoded(tiers), true, record.Revision, nil
	}
	return "", false, record.Revision, invalid()
}

func writePolicySetting(ctx context.Context, tx *sql.Tx, scope core.Scope, key string, value *string, expected int64) (int64, error) {
	input := PolicyConfiguration{ExpectedRevision: &expected}
	record, err := readPolicy(ctx, tx, scope.ProjectID)
	switch {
	case hasCode(err, "reviews_policy_unconfigured"):
		if key != settingsmodel.RequiredChannels {
			return 0, core.Fail("reviews_policy_unconfigured", "Set settings.review.required_channels first; the other policy settings build on it.", 409)
		}
	case err != nil:
		return 0, err
	default:
		p := record.Policy
		input.RequiredChannels, input.MaxReviewFiles, input.RoundDefaults, input.BlockReviewsOnIncomingFindings = p.RequiredChannels, p.MaxReviewFiles, p.RoundDefaults, p.BlockReviewsOnIncomingFindings
		if input.RoundSizeTiers, err = readRevisionTiers(ctx, tx, record); err != nil {
			return 0, err
		}
	}
	text := ""
	if value != nil {
		text = *value
	}
	switch key {
	case settingsmodel.RequiredChannels:
		if value == nil {
			return 0, settingRequired("Required channels")
		}
		input.RequiredChannels = channelList(text)
	case settingsmodel.MaxReviewFiles:
		input.MaxReviewFiles = 0
		if value != nil {
			if input.MaxReviewFiles, err = strconv.ParseInt(text, 10, 64); err != nil {
				return 0, invalid()
			}
		}
	case settingsmodel.BlockOnIncoming:
		input.BlockReviewsOnIncomingFindings = text == settingsmodel.On
	case settingsmodel.RoundDefaults:
		input.RoundDefaults = nil
		if value != nil {
			var defaults RoundDefaults
			if json.Unmarshal([]byte(text), &defaults) != nil {
				return 0, core.Fail("validation_failed", `Give round limits as JSON, for example {"hosted":{"minimum":1,"maximum":2},"cli":{"minimum":1,"maximum":3}}.`, 400)
			}
			input.RoundDefaults, input.RoundSizeTiers = &defaults, nil
		}
	case settingsmodel.RoundSizeTiers:
		input.RoundSizeTiers = nil
		if value != nil {
			var tiers reviewtiers.Table
			if json.Unmarshal([]byte(text), &tiers) != nil {
				return 0, core.Fail("validation_failed", "Give three round size tiers as JSON, in the shape review_policy_read shows.", 400)
			}
			input.RoundSizeTiers, input.RoundDefaults = &tiers, nil
		}
	default:
		return 0, invalid()
	}
	input, policy, err := checkedPolicy(scope, input)
	if err != nil {
		return 0, err
	}
	receipt, err := configurePolicyTx(ctx, tx, scope, input, policy)
	return receipt.Revision, err
}
