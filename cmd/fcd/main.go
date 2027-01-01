package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"flag"
	"io"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"syscall"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/apiroutes"
	"github.com/FireController-FireDevOps/FireController/internal/backup"
	"github.com/FireController-FireDevOps/FireController/internal/backuphealth"
	"github.com/FireController-FireDevOps/FireController/internal/core"
	"github.com/FireController-FireDevOps/FireController/internal/githubhook"
	"github.com/FireController-FireDevOps/FireController/internal/inbox"
	"github.com/FireController-FireDevOps/FireController/internal/instancehealth"
	"github.com/FireController-FireDevOps/FireController/internal/jobs"
	"github.com/FireController-FireDevOps/FireController/internal/mcpadapter"
	"github.com/FireController-FireDevOps/FireController/internal/oauth"
	"github.com/FireController-FireDevOps/FireController/internal/pagepicture"
	"github.com/FireController-FireDevOps/FireController/internal/presentation"
	"github.com/FireController-FireDevOps/FireController/internal/projectmap"
	"github.com/FireController-FireDevOps/FireController/internal/publicsite"
	"github.com/FireController-FireDevOps/FireController/internal/retention"
	"github.com/FireController-FireDevOps/FireController/internal/reviewexec"
	"github.com/FireController-FireDevOps/FireController/internal/reviewruntime"
	"github.com/FireController-FireDevOps/FireController/internal/reviews"
	"github.com/FireController-FireDevOps/FireController/internal/search"
	"github.com/FireController-FireDevOps/FireController/internal/server"
	"github.com/FireController-FireDevOps/FireController/internal/webui"
)

// Allow in-flight mutations to finish their composed route budgets: a project
// creation can spend five seconds resolving its repository, then two seconds
// each waiting for writer admission and running the transaction.
const httpShutdownDrainBudget = 10 * time.Second

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	os.Exit(run(ctx, os.Args[1:], os.Stdout, os.Stderr))
}

// The optional projection only needs a catalog read, but still receives
// the same per-domain startup budget as a schema check in a writer transaction.
func validateStartupActiveQueueProjection(parent context.Context, store *core.Store, budget time.Duration) error {
	ctx, cancel := context.WithTimeout(parent, budget)
	defer cancel()
	err := reviews.ValidateInstalledActiveQueueProjectionSchema(ctx, store)
	var failure *core.Error
	if errors.As(err, &failure) && (failure.Code == "schema_invalid" || failure.Code == "schema_unsupported") {
		return err
	}
	deadline, _ := ctx.Deadline()
	if errors.Is(ctx.Err(), context.DeadlineExceeded) || ctx.Err() == nil && !time.Now().Before(deadline) {
		return core.Fail("schema_migration_timeout", "Startup active review queue projection validation exceeded its schema deadline; investigate before restarting.", 500)
	}
	return err
}

func run(ctx context.Context, args []string, stdout, stderr io.Writer) (exitCode int) {
	stderr = &daemonDiagnosticWriter{writer: stderr}
	if len(args) > 0 && args[0] == "catalog-check" {
		return runCatalogCheckCommand(ctx, args[1:], stdout, stderr)
	}
	if len(args) > 0 && args[0] == "migrate" {
		return runMigrateCommand(ctx, args[1:], stdout, stderr)
	}
	if len(args) > 0 && (args[0] == "backup-push-batch" || args[0] == "backup-installation-inspect" || args[0] == "backup-push" || args[0] == "backup-fetch" || args[0] == "backup-offsite-status") {
		return runOffsiteCommand(ctx, args[0], args[1:], stdout, stderr)
	}
	if len(args) > 0 && args[0] == "restore-resume-providers" {
		return runProviderResumptionCommand(ctx, args[1:], stdout, stderr)
	}
	if len(args) > 0 && (args[0] == "backup" || args[0] == "backup-inspect" || args[0] == "backup-status" || args[0] == "restore" || args[0] == "restore-activate") {
		return runBackupCommand(ctx, args[0], args[1:], stdout, stderr)
	}
	flags := flag.NewFlagSet("fcd", flag.ContinueOnError)
	flags.SetOutput(stderr)
	dataDir := flags.String("data-dir", "", "private local data directory (required)")
	listen := flags.String("listen", "127.0.0.1:8080", "loopback HTTP listen address")
	var remoteMCP mcpadapter.RemoteConfig
	var pictures pagepicture.Config
	flags.BoolVar(&pictures.Enabled, "page-pictures-enabled", false, "enable view-only page pictures at startup")
	flags.StringVar(&pictures.Service, "page-picture-service", "", "private page capture service origin")
	flags.StringVar(&pictures.Origin, "page-picture-origin", "", "site origin for page capture")
	flags.StringVar(&remoteMCP.Origin, "remote-mcp-origin", "", "canonical HTTPS origin for worker-bound Streamable HTTP")
	flags.Func("remote-mcp-allowed-origin", "additional permitted HTTPS Origin header (repeatable)", func(origin string) error {
		remoteMCP.AllowedOrigins = append(remoteMCP.AllowedOrigins, origin)
		return nil
	})
	tokenFile := flags.String("github-token-file", "", "optional private GitHub credential file")
	githubWebhookSecretFile := flags.String("github-webhook-secret-file", "", "optional private GitHub webhook secret file; enables signed observation hints")
	mergeGateConfigPath := flags.String("merge-gate-config", "", "optional private GitHub App configuration for the review merge gate")
	reviewCatalog := flags.String("review-catalog", "", "optional private native CLI capability catalog")
	backupDestination := flags.String("backup-destination", "", "explicit managed backup root")
	backupInterval := flags.Duration("backup-interval", 0, "managed backup interval, 1m through 720h")
	backupKeep := flags.Int("backup-keep", 0, "managed verified bundles to retain, 1 through 1000")
	backupPhaseLease := flags.String("backup-phase-lease", "", "optional absolute path to the shared managed backup phase lease")
	var backupHealthFiles []string
	flags.Func("backup-offsite-health-file", "optional private redacted offsite backup status file (repeatable, maximum eight)", func(path string) error {
		backupHealthFiles = append(backupHealthFiles, path)
		return backuphealth.ValidateFiles(backupHealthFiles)
	})
	healthPushFile := flags.String("health-push-url-file", "", "optional owner-private regular file holding one secret HTTPS ntfy topic URL; on Windows the administrator must verify that the file and its containing path are private to the daemon account, including inherited permissions (fcd does not verify Windows ACLs; leave unset if unverified)")
	backupTimeout := flags.Duration("backup-timeout", 0, "managed attempt deadline, default 5m and maximum 24h")
	retentionInterval := flags.Duration("retention-interval", retention.DefaultInterval, "database history maintenance interval when using a shared backup phase lease; 0 disables maintenance")
	retentionDryRun := flags.Bool("retention-dry-run", false, "report eligible history without deleting it")
	retentionReviewHistory := flags.Duration("retention-review-history", retention.DefaultHistory, "review history horizon")
	retentionJobHistory := flags.Duration("retention-job-history", retention.DefaultHistory, "job history horizon")
	retentionDiagnostics := flags.Duration("retention-diagnostics", retention.DefaultDiagnostics, "review diagnostic history horizon")
	retentionReviewInternals := flags.Duration("retention-review-internals", 90*24*time.Hour, "retained review-internals horizon once the PR closes")
	schemaMigrationTimeout := flags.String("schema-migration-timeout", core.DefaultSchemaMigrationTimeout.String(), "startup deadline per domain schema including backfill, positive and at most 24h (does not change live write deadlines)")
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if flags.NArg() != 0 || *dataDir == "" || !loopback(*listen) {
		diagnostic(stderr, "configuration_invalid", "Provide --data-dir and a loopback --listen address.")
		return 2
	}
	remoteMCP.PagePictures = pictures.Enabled
	if err := remoteMCP.Validate(); err != nil {
		diagnostic(stderr, "configuration_invalid", err.Error())
		return 2
	}
	migrationTimeout, parseErr := time.ParseDuration(*schemaMigrationTimeout)
	if parseErr != nil {
		diagnostic(stderr, "configuration_invalid", "Use a positive --schema-migration-timeout of at most 24h.")
		return 2
	}
	if err := core.ValidateSchemaMigrationTimeout(migrationTimeout); err != nil {
		diagnosticError(stderr, err)
		return 2
	}
	storeOption := core.WithSchemaMigrationTimeout(migrationTimeout)
	providedBackupFlags := map[string]bool{}
	if err := pictures.Validate(); err != nil {
		diagnostic(stderr, "configuration_invalid", err.Error())
		return 2
	}
	flags.Visit(func(f *flag.Flag) { providedBackupFlags[f.Name] = true })
	hasSchedule := providedBackupFlags["backup-destination"] || providedBackupFlags["backup-interval"] || providedBackupFlags["backup-keep"]
	if hasSchedule && (!providedBackupFlags["backup-destination"] || !providedBackupFlags["backup-interval"] || !providedBackupFlags["backup-keep"] || *backupDestination == "" || *backupInterval <= 0 || *backupKeep <= 0) || providedBackupFlags["backup-timeout"] && (!hasSchedule || *backupTimeout <= 0) || providedBackupFlags["backup-phase-lease"] && (!hasSchedule || *backupPhaseLease == "") {
		diagnostic(stderr, "configuration_invalid", "Configure --backup-destination, --backup-interval and --backup-keep together; --backup-timeout requires a schedule and a positive duration; --backup-phase-lease requires a schedule and an absolute lease path.")
		return 2
	}
	schedule, err := backup.ValidateScheduleConfig(*dataDir, backup.ScheduleConfig{Destination: *backupDestination, Interval: *backupInterval, Keep: *backupKeep, Timeout: *backupTimeout, PhaseLease: *backupPhaseLease})
	if err != nil {
		diagnosticError(stderr, err)
		return 2
	}
	retentionConfig := retention.Config{
		Interval: *retentionInterval, DryRun: *retentionDryRun, ReviewHistory: *retentionReviewHistory,
		JobHistory: *retentionJobHistory, Diagnostics: *retentionDiagnostics, ReviewInternals: *retentionReviewInternals,
		PhaseLease: schedule.PhaseLease,
	}
	if retentionConfig.PhaseLease != "" {
		if err := retentionConfig.Validate(); err != nil || retentionConfig.ReviewInternals <= 0 {
			diagnostic(stderr, "configuration_invalid", "Use a nonnegative retention interval and positive history horizons.")
			return 2
		}
	}
	if err := backup.CheckDataDirectory(*dataDir); err != nil {
		diagnosticError(stderr, err)
		return 3
	}
	// Existing restores must be fenced before reading any operator credential.
	// New installations still validate optional credentials before creating state.
	var store *core.Store
	var boot *instancehealth.Boot
	defer func() {
		if boot != nil && exitCode == 0 {
			if err := boot.CleanShutdown(ctx, time.Now()); err != nil {
				diagnosticError(stderr, err)
				exitCode = 3
			}
		}
		if store != nil {
			_ = store.Close()
		}
	}()
	_, existingErr := os.Lstat(filepath.Join(*dataDir, "firecontroller.sqlite"))
	if existingErr == nil {
		if err := upgradeInstalledV7(ctx, *dataDir, migrationTimeout, storeOption); err != nil {
			diagnosticError(stderr, err)
			return 3
		}
		var err error
		store, err = openGuardedDaemonStore(ctx, *dataDir, storeOption, reviews.WithIntegratedQueueAuthority())
		if err != nil {
			diagnosticError(stderr, err)
			return 3
		}
		boot, err = instancehealth.RecordBoot(ctx, store, time.Now(), instancehealth.BootConfiguration)
		if err != nil {
			diagnosticError(stderr, err)
			return 3
		}
	} else if !errors.Is(existingErr, os.ErrNotExist) {
		diagnostic(stderr, "storage_unavailable", "The private database file is unavailable or unsafe.")
		return 3
	}
	var recovery backup.RecoveryStatus
	if store != nil {
		recovery, err = backup.ReadRecoveryStatus(ctx, store)
		if err != nil {
			diagnosticError(stderr, err)
			return 3
		}
	}
	var webhookSecret []byte
	var catalog reviewruntime.Catalog
	var resolver server.RepositoryResolver
	var mergeGate mergeGateConfig
	if !recovery.ProvidersHeld {
		webhookSecret, err = loadGitHubWebhookSecret(*githubWebhookSecretFile)
		if err != nil {
			diagnosticError(stderr, err)
			return 3
		}
		catalog, err = reviewruntime.LoadCatalog(*reviewCatalog)
		if err != nil {
			diagnosticError(stderr, err)
			return 3
		}
		mergeGate, err = loadMergeGateConfig(*mergeGateConfigPath, *dataDir)
		if err != nil {
			diagnosticError(stderr, err)
			return 3
		}
		resolver, err = server.GitHubResolver(*tokenFile)
		if err != nil {
			diagnosticError(stderr, err)
			return 3
		}
	}
	var pusher *instancehealth.Pusher
	if *healthPushFile != "" {
		pusher, err = instancehealth.LoadPusher(*healthPushFile)
		if err != nil {
			diagnostic(stderr, "configuration_invalid", "The --health-push-url-file must be a readable regular file holding one HTTPS topic URL. On Unix it must deny group and other access. Administrators must verify Windows ACL privacy; fcd does not check it.")
			return 2
		}
	}
	address := *listen
	if host, port, _ := net.SplitHostPort(address); host == "localhost" {
		address = net.JoinHostPort("127.0.0.1", port)
	}
	if store == nil {
		store, err = openGuardedDaemonStore(ctx, *dataDir, storeOption, reviews.WithIntegratedQueueAuthority())
		if err != nil {
			diagnosticError(stderr, err)
			return 3
		}
	}
	if boot == nil {
		boot, err = instancehealth.RecordBoot(ctx, store, time.Now(), instancehealth.BootSchemas)
	} else {
		err = boot.SetStage(ctx, instancehealth.BootSchemas)
	}
	if err != nil {
		diagnosticError(stderr, err)
		return 3
	}
	if err = ensureDaemonStorage(ctx, store, false, daemonStorageStartup{migrationTimeout: migrationTimeout, boot: boot}); err != nil {
		diagnosticError(stderr, err)
		return 3
	}
	if err = backup.ValidateStartupCatalog(ctx, store); err != nil {
		diagnosticError(stderr, err)
		return 3
	}
	backupManager, err := backup.NewManagerContext(ctx, store, *dataDir, schedule)
	if err != nil {
		diagnosticError(stderr, err)
		return 3
	}
	if err = boot.SetStage(ctx, instancehealth.BootService); err != nil {
		diagnosticError(stderr, err)
		return 3
	}
	if err = boot.ReportPrevious(ctx); err != nil {
		diagnosticError(stderr, err)
		return 3
	}
	resultWaitLifetime, cancelOperationWaits := context.WithCancel(ctx)
	defer cancelOperationWaits()
	execution, drivers, err := buildReviewExecution(store, *dataDir, catalog, reviewexec.WithResultWaitLifetime(resultWaitLifetime))
	if err != nil {
		diagnosticError(stderr, err)
		return 3
	}
	monitor := instancehealth.New(store, instancehealth.Config{
		DataDir: *dataDir, BranchCI: branchCIReaders(execution, drivers), OffsiteFiles: backupHealthFiles,
		LocalBackup: backup.ReadHealthRecord, Pusher: pusher,
		Report: func(err error) {
			watchReadFailed := errors.Is(err, instancehealth.ErrBranchPushWatchRead)
			if watchReadFailed {
				diagnostic(stderr, "health_branch_push_watch_read_failed", "The instance health monitor could not read watched-branch notification eligibility.")
			}
			clearanceFailed := errors.Is(err, instancehealth.ErrBranchPushClearanceFallback)
			if clearanceFailed {
				diagnostic(stderr, "health_branch_push_clearance_fallback_failed", "The instance health monitor could not complete its branch clearance fallback.")
			}
			if errors.Is(err, instancehealth.ErrBranchContactDelivery) {
				diagnostic(stderr, "health_branch_contact_failed", "The instance health monitor committed its branch check but could not deliver a branch contact notice.")
				if !errors.Is(err, instancehealth.ErrScheduledInbox) {
					return
				}
			}
			if errors.Is(err, instancehealth.ErrScheduledInbox) {
				diagnostic(stderr, "health_inbox_failed", "The instance health monitor could not deliver due inbox notices.")
				return
			}
			receiptFailed := errors.Is(err, instancehealth.ErrBranchPushReceipt)
			if receiptFailed {
				diagnostic(stderr, "health_branch_push_receipt_failed", "The instance health monitor delivered a branch notification but could not record its receipt. It may retry.")
			}
			if errors.Is(err, instancehealth.ErrScheduledPush) {
				diagnostic(stderr, "health_push_failed", "The instance health monitor could not deliver a scheduled notification.")
				return
			}
			if receiptFailed || watchReadFailed || clearanceFailed {
				return
			}
			diagnostic(stderr, "health_monitor_failed", "The instance health monitor could not complete a scheduled check.")
		},
	})
	var oauthServer *oauth.Server
	var acceptsOAuthHost func(string) bool
	if remoteMCP.Origin != "" {
		oauthServer = oauth.New(store, remoteMCP.Origin)
		acceptsOAuthHost = oauthServer.AcceptsHost
	}
	var hook http.Handler
	if len(webhookSecret) > 0 {
		hook, err = githubhook.New(webhookSecret, execution.QueueGitHubHint)
		if err != nil {
			diagnostic(stderr, "configuration_invalid", "The GitHub webhook configuration is invalid.")
			return 3
		}
	}
	mux := newDaemonRoutesWithPagePictures(ctx, store, execution, hook, monitor, pictures, server.WithRepositoryResolver(resolver), server.WithBrowser(webui.Handler(acceptsOAuthHost)))
	searchIndex := search.New(store, *dataDir)
	searchIndex.Register(mux)
	searchCtx, cancelSearch := context.WithCancel(ctx)
	searchDone := searchIndex.Run(searchCtx)
	defer func() {
		cancelSearch()
		<-searchDone
	}()
	var listenConfig net.ListenConfig
	listener, err := listenConfig.Listen(ctx, "tcp", address)
	if err != nil {
		diagnostic(stderr, "listen_failed", "The loopback listener could not be started.")
		return 3
	}
	if !validateLoopbackListener(listener) {
		diagnostic(stderr, "configuration_invalid", "The bound listener must use a loopback TCP address.")
		return 2
	}
	defer listener.Close()
	if remoteMCP.Origin != "" {
		handler, closeRemote, err := mcpadapter.NewRemoteHandler(ctx, store, remoteMCP, listener.Addr().String())
		if err != nil {
			diagnostic(stderr, "configuration_invalid", err.Error())
			return 3
		}
		defer closeRemote()
		mux.Handle("/mcp", handler)
		oauthServer.Register(mux)
	}

	reviewCtx, cancelReviews := context.WithCancel(ctx)
	var reviewDone <-chan error
	if !recovery.ProvidersHeld {
		reviewDone, err = startReviewWorkers(reviewCtx, execution, drivers, stderr)
	}
	defer func() {
		cancelReviews()
		if reviewDone == nil {
			return
		}
		select {
		case reviewErr := <-reviewDone:
			if reviewErr != nil {
				diagnosticError(stderr, reviewErr)
				exitCode = 3
			}
		case <-time.After(12 * time.Second):
			diagnostic(stderr, "shutdown_failed", "Native review workers did not settle within the shutdown budget; inspect retained evidence before restarting.")
			exitCode = 3
		}
	}()
	if err != nil {
		cancelReviews()
		diagnosticError(stderr, err)
		return 3
	}
	if mergeGateDone := startMergeGate(reviewCtx, mergeGate, execution, drivers, stderr); mergeGateDone != nil {
		defer func() {
			cancelReviews()
			select {
			case <-mergeGateDone:
			case <-time.After(12 * time.Second):
				diagnostic(stderr, "shutdown_failed", "The GitHub merge gate did not settle within the shutdown budget.")
				exitCode = 3
			}
		}()
	}
	if !recovery.ProvidersHeld && retentionConfig.PhaseLease != "" {
		retentionDone := startRetentionWorker(reviewCtx, store, *dataDir, retentionConfig, stderr)
		if retentionDone != nil {
			defer func() {
				cancelReviews()
				select {
				case <-retentionDone:
				case <-time.After(12 * time.Second):
					diagnostic(stderr, "shutdown_failed", "Database retention did not settle within the shutdown budget.")
					exitCode = 3
				}
			}()
		}
	}
	backupDone := startBackupWorker(reviewCtx, backupManager, schedule.Destination != "", func(err error) { diagnosticError(stderr, err) })
	defer func() {
		cancelReviews()
		if err := waitBackupWorker(backupDone, 12*time.Second); err != nil {
			diagnosticError(stderr, err)
			exitCode = 3
		}
	}()
	if err = boot.SetStage(ctx, instancehealth.BootServing); err != nil {
		cancelOperationWaits()
		diagnosticError(stderr, err)
		return 3
	}
	srv := newHTTPServer(ctx, core.CompressJSON(mux))
	_ = json.NewEncoder(stdout).Encode(map[string]string{"event": "listening", "address": listener.Addr().String(), "instance_id": store.InstanceID()})
	done := make(chan error, 1)
	go func() { done <- srv.Serve(listener) }()
	healthDone := monitor.Run(reviewCtx)
	defer func() {
		cancelReviews()
		select {
		case <-healthDone:
		case <-time.After(12 * time.Second):
			diagnostic(stderr, "shutdown_failed", "The instance health monitor did not settle within the shutdown budget.")
			exitCode = 3
		}
	}()
	// Ensure result collectors detach before the worker and HTTP shutdown waits
	// on every exit path, while ordinary in-flight mutations keep draining.
	defer cancelOperationWaits()
	select {
	case err := <-done:
		if !errors.Is(err, http.ErrServerClosed) {
			diagnostic(stderr, "serve_failed", "The HTTP service stopped unexpectedly.")
			return 3
		}
	case <-ctx.Done():
		cancelOperationWaits()
		if err = shutdownHTTPServer(srv, httpShutdownDrainBudget); err != nil {
			diagnostic(stderr, "shutdown_failed", "The HTTP service required forced shutdown.")
			return 3
		}
		<-done
	case backupErr := <-backupDone:
		cancelOperationWaits()
		cancelReviews()
		shutdownErr := shutdownHTTPServer(srv, httpShutdownDrainBudget)
		<-done
		if backupErr != nil {
			diagnosticError(stderr, backupErr)
			return 3
		}
		if shutdownErr != nil || ctx.Err() == nil {
			diagnostic(stderr, "backup_worker_stopped", "The managed backup worker stopped unexpectedly.")
			return 3
		}
	case reviewErr := <-reviewDone:
		cancelOperationWaits()
		cancelReviews()
		shutdownErr := shutdownHTTPServer(srv, httpShutdownDrainBudget)
		<-done
		if reviewErr != nil {
			diagnosticError(stderr, reviewErr)
			return 3
		}
		if shutdownErr != nil || ctx.Err() == nil {
			diagnostic(stderr, "review_execution_stopped", "The native review supervisor stopped unexpectedly.")
			return 3
		}
	}
	return 0
}

// newDaemonRoutes composes the daemon's existing live routes and discovery index.
func newDaemonRoutes(ctx context.Context, store *core.Store, execution *reviewexec.Engine, monitor *instancehealth.Monitor, options ...server.Option) *apiroutes.Recorder {
	return newDaemonRoutesWithPagePictures(ctx, store, execution, nil, monitor, pagepicture.Config{}, options...)
}
func newDaemonRoutesWithPagePictures(ctx context.Context, store *core.Store, execution *reviewexec.Engine, hook http.Handler, monitor *instancehealth.Monitor, pictures pagepicture.Config, options ...server.Option) *apiroutes.Recorder {
	mux := apiroutes.New()
	pagepicture.Register(mux, store, pictures, ctx)
	server.Register(mux, store, options...)
	apiroutes.RegisterIndex(mux, store)
	jobs.Register(mux, store, jobs.WithPublicProjection(func(ctx context.Context, tx *sql.Tx, project string, changedJobs []string) error {
		return publicsite.RefreshForJobs(ctx, tx, project, changedJobs, reviews.PublicSiteReviewFacts)
	}))
	projectmap.Register(mux, store)
	presentation.Register(mux, store)
	inbox.Register(mux, store)
	instancehealth.Register(mux, store, monitor)
	instancehealth.RegisterBackupHealth(mux, store, monitor, nil)
	reviews.Register(mux, store, reviews.Readers{WakeMergeGate: execution.WakeMergeGate, Health: execution.ObservationHealth})
	publicsite.New(store, reviews.PublicSiteReviewFacts).Register(mux, ctx)
	execution.Register(mux)
	if hook != nil {
		apiroutes.Private(mux).Handle("POST /api/v1/hooks/github", hook)
	}
	server.RegisterMessageStream(mux, store, ctx)
	server.RegisterProjectStream(mux, store, ctx)
	jobs.RegisterHostWakeStream(mux, store, ctx)
	return mux
}

func validateLoopbackListener(listener net.Listener) bool {
	address, ok := listener.Addr().(*net.TCPAddr)
	if ok && address != nil && address.IP.IsLoopback() {
		return true
	}
	_ = listener.Close()
	return false
}

func newHTTPServer(signalContext context.Context, handler http.Handler) *http.Server {
	srv := &http.Server{Handler: handler, BaseContext: func(net.Listener) context.Context { return context.WithoutCancel(signalContext) }, ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 10 * time.Second, WriteTimeout: 10 * time.Second, IdleTimeout: 30 * time.Second, MaxHeaderBytes: 16 << 10}
	// A browser or proxy may open a spare connection and never send a request.
	// After one second, close sockets still tracked as unused. This is cleanup
	// timing during shutdown, not a grace period for starting requests.
	var unused unusedConnections
	srv.ConnState = unused.state
	srv.RegisterOnShutdown(func() {
		time.Sleep(time.Second)
		unused.closeUnused()
	})
	return srv
}

func shutdownHTTPServer(srv *http.Server, timeout time.Duration) error {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	if err := srv.Shutdown(ctx); err != nil {
		_ = srv.Close()
		return err
	}
	return nil
}

func loopback(address string) bool {
	host, port, err := net.SplitHostPort(address)
	if err != nil {
		return false
	}
	n, err := strconv.Atoi(port)
	if err != nil || n < 0 || n > 65535 {
		return false
	}
	return host == "localhost" || net.ParseIP(host).IsLoopback()
}
func diagnostic(w io.Writer, code, message string) {
	_ = json.NewEncoder(w).Encode(map[string]any{"error": map[string]string{"code": code, "message": message}})
}
func diagnosticError(w io.Writer, err error) {
	var failure *core.Error
	if errors.As(err, &failure) {
		diagnostic(w, failure.Code, failure.Message)
	} else {
		diagnostic(w, "internal_error", "The service could not be started.")
	}
}
