package main

import (
	"context"
	"errors"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/backup"
	"github.com/FireController-FireDevOps/FireController/internal/coordimport"
	"github.com/FireController-FireDevOps/FireController/internal/core"
	"github.com/FireController-FireDevOps/FireController/internal/historycollect"
	"github.com/FireController-FireDevOps/FireController/internal/inbox"
	"github.com/FireController-FireDevOps/FireController/internal/instancehealth"
	"github.com/FireController-FireDevOps/FireController/internal/jobs"
	"github.com/FireController-FireDevOps/FireController/internal/opvars"
	"github.com/FireController-FireDevOps/FireController/internal/presentation"
	"github.com/FireController-FireDevOps/FireController/internal/projectmap"
	"github.com/FireController-FireDevOps/FireController/internal/publicsite"
	"github.com/FireController-FireDevOps/FireController/internal/reviewexec"
	"github.com/FireController-FireDevOps/FireController/internal/reviews"
	"github.com/FireController-FireDevOps/FireController/internal/tracking"
)

type daemonStorageStartup struct {
	migrationTimeout time.Duration
	boot             *instancehealth.Boot
}

func ensureDaemonStorage(ctx context.Context, store *core.Store, installProjection bool, startup ...daemonStorageStartup) error {
	// Backfill admission is a schema read and gets the same startup budget as
	// other domain checks. There are no registered consumers in this lineage.
	checkBackfills := func() error {
		if len(startup) == 0 {
			return store.CheckBackfills(ctx, nil)
		}
		check, cancel := context.WithTimeout(ctx, startup[0].migrationTimeout)
		defer cancel()
		err := store.CheckBackfills(check, nil)
		var failure *core.Error
		if errors.As(err, &failure) && (failure.Code == "schema_invalid" || failure.Code == "schema_unsupported") {
			return err
		}
		deadline, _ := check.Deadline()
		if errors.Is(check.Err(), context.DeadlineExceeded) || check.Err() == nil && !time.Now().Before(deadline) {
			return core.Fail("schema_migration_timeout", "Startup backfill validation exceeded its schema deadline; investigate before restarting.", 500)
		}
		return err
	}
	// Refuse a pending marker before installing any held domain objects.
	if err := checkBackfills(); err != nil {
		return err
	}
	if err := jobs.EnsureSchema(ctx, store); err != nil {
		return err
	}
	if err := projectmap.EnsureSchema(ctx, store); err != nil {
		return err
	}
	if err := presentation.EnsureSchema(ctx, store); err != nil {
		return err
	}
	if err := inbox.EnsureSchema(ctx, store); err != nil {
		return err
	}
	for _, ensure := range []func(context.Context, *core.Store) error{inbox.EnsureRolesSchema, coordimport.EnsureSchema, opvars.EnsureSchema, tracking.EnsureSchema, historycollect.EnsureSchema} {
		if err := ensure(ctx, store); err != nil {
			return err
		}
	}
	if err := reviews.EnsureSchema(ctx, store); err != nil {
		return err
	}
	if installProjection {
		if err := reviews.EnsureActiveQueueProjectionSchema(ctx, store); err != nil {
			return err
		}
	}
	if len(startup) > 0 {
		if err := validateStartupActiveQueueProjection(ctx, store, startup[0].migrationTimeout); err != nil {
			return err
		}
	} else if err := reviews.ValidateInstalledActiveQueueProjectionSchema(ctx, store); err != nil {
		return err
	}
	if err := publicsite.EnsureSchema(ctx, store); err != nil {
		return err
	}
	for _, ensure := range []func(context.Context, *core.Store) error{reviewexec.EnsureSchema, reviewexec.EnsureEvidenceSchema, reviewexec.EnsureAdjudicationSchema, reviewexec.EnsurePolicySchema} {
		if err := ensure(ctx, store); err != nil {
			return err
		}
	}
	if err := instancehealth.EnsureSchema(ctx, store); err != nil {
		return err
	}
	if len(startup) > 0 && startup[0].boot != nil {
		if err := startup[0].boot.SetStage(ctx, instancehealth.BootBackups); err != nil {
			return err
		}
	}
	for _, ensure := range []func(context.Context) error{store.EnsureOAuthSchema, store.EnsureConnectorEventsSchema} {
		if err := ensure(ctx); err != nil {
			return err
		}
	}
	if err := backup.EnsureManagedSchema(ctx, store); err != nil {
		return err
	}
	// No online backfill consumer is registered in this schema lineage yet.
	// Refuse unknown pending markers rather than serving incomplete data.
	return checkBackfills()
}
