package main

import (
	"context"
	"time"

	"github.com/benhook1013/FireController/internal/backup"
	"github.com/benhook1013/FireController/internal/coordimport"
	"github.com/benhook1013/FireController/internal/core"
	"github.com/benhook1013/FireController/internal/historycollect"
	"github.com/benhook1013/FireController/internal/inbox"
	"github.com/benhook1013/FireController/internal/instancehealth"
	"github.com/benhook1013/FireController/internal/jobs"
	"github.com/benhook1013/FireController/internal/opvars"
	"github.com/benhook1013/FireController/internal/presentation"
	"github.com/benhook1013/FireController/internal/projectmap"
	"github.com/benhook1013/FireController/internal/publicsite"
	"github.com/benhook1013/FireController/internal/reviewexec"
	"github.com/benhook1013/FireController/internal/reviews"
	"github.com/benhook1013/FireController/internal/tracking"
)

type daemonStorageStartup struct {
	migrationTimeout time.Duration
	boot             *instancehealth.Boot
}

func ensureDaemonStorage(ctx context.Context, store *core.Store, installProjection bool, startup ...daemonStorageStartup) error {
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
	if len(startup) > 0 {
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
	return nil
}
