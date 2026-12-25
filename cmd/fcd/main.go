package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"flag"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"regexp"
	"strconv"
	"sync"
	"syscall"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/apiroutes"
	"github.com/FireController-FireDevOps/FireController/internal/backup"
	"github.com/FireController-FireDevOps/FireController/internal/backuphealth"
	"github.com/FireController-FireDevOps/FireController/internal/clientbundle"
	"github.com/FireController-FireDevOps/FireController/internal/coordimport"
	"github.com/FireController-FireDevOps/FireController/internal/core"
	"github.com/FireController-FireDevOps/FireController/internal/githubhook"
	"github.com/FireController-FireDevOps/FireController/internal/historycollect"
	"github.com/FireController-FireDevOps/FireController/internal/inbox"
	"github.com/FireController-FireDevOps/FireController/internal/instancehealth"
	"github.com/FireController-FireDevOps/FireController/internal/jobs"
	"github.com/FireController-FireDevOps/FireController/internal/logring"
	"github.com/FireController-FireDevOps/FireController/internal/maintenance"
	"github.com/FireController-FireDevOps/FireController/internal/mcpadapter"
	"github.com/FireController-FireDevOps/FireController/internal/oauth"
	"github.com/FireController-FireDevOps/FireController/internal/opvars"
	"github.com/FireController-FireDevOps/FireController/internal/pagepicture"
	"github.com/FireController-FireDevOps/FireController/internal/pagepicturemodel"
	"github.com/FireController-FireDevOps/FireController/internal/presentation"
	"github.com/FireController-FireDevOps/FireController/internal/projectmap"
	"github.com/FireController-FireDevOps/FireController/internal/publicsite"
	"github.com/FireController-FireDevOps/FireController/internal/publicview"
	"github.com/FireController-FireDevOps/FireController/internal/retention"
	"github.com/FireController-FireDevOps/FireController/internal/reviewexec"
	"github.com/FireController-FireDevOps/FireController/internal/reviewprovider"
	"github.com/FireController-FireDevOps/FireController/internal/reviewruntime"
	"github.com/FireController-FireDevOps/FireController/internal/reviews"
	"github.com/FireController-FireDevOps/FireController/internal/search"
	"github.com/FireController-FireDevOps/FireController/internal/server"
	"github.com/FireController-FireDevOps/FireController/internal/tracking"
	"github.com/FireController-FireDevOps/FireController/internal/webui"
	"github.com/FireController-FireDevOps/FireController/internal/workstyle"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	os.Exit(run(ctx, os.Args[1:], os.Stdout, os.Stderr))
}

var teeLogsOnce sync.Once

func run(ctx context.Context, args []string, stdout, stderr io.Writer) (exitCode int) {
	stderr = &daemonDiagnosticWriter{writer: stderr}
	if len(args) > 0 && (args[0] == "backup-installation-inspect" || args[0] == "backup-push-batch" || args[0] == "backup-push" || args[0] == "backup-fetch" || args[0] == "backup-offsite-status") {
		return runOffsiteCommand(ctx, args[0], args[1:], stdout, stderr)
	}
	if len(args) == 1 && args[0] == daemonLockCapability {
		// The deploy helper asks a candidate image whether it takes the daemon
		// lock; older images refuse the unknown argument.
		_, _ = io.WriteString(stdout, daemonLockCapability+"\n")
		return 0
	}
	if len(args) > 0 && args[0] == "catalog-check" {
		return runCatalogCheckCommand(ctx, args[1:], stdout, stderr)
	}
	if len(args) > 0 && args[0] == "migrate" {
		return runMigrateCommand(ctx, args[1:], stdout, stderr)
	}
	if len(args) > 0 && args[0] == "replay-reviews" {
		return runReplayReviewsCommand(ctx, args[1:], stdout, stderr)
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
	proxyListen := flags.String("proxy-listen", "", "optional second HTTP listen address, IP and port, for a TLS proxy outside this host or container")
	var remoteMCP mcpadapter.RemoteConfig
	var pagePictures pagepicture.Config
	flags.StringVar(&pagePictures.Service, "page-picture-service", "", "separate page picture browser service: \"socket\" for one on this machine (docs/page-pictures.md), or its origin; requires --page-picture-origin")
	flags.StringVar(&pagePictures.Origin, "page-picture-origin", "", "this site's canonical origin, as the page picture browser opens it")
	flags.StringVar(&remoteMCP.Origin, "remote-mcp-origin", "", "canonical HTTPS origin; explicitly enables worker-bound Streamable HTTP at /mcp")
	flags.Func("remote-mcp-allowed-origin", "additional permitted HTTPS Origin header (repeatable)", func(origin string) error {
		remoteMCP.AllowedOrigins = append(remoteMCP.AllowedOrigins, origin)
		return nil
	})
	tokenFile := flags.String("github-token-file", "", "optional private GitHub credential file")
	githubWebhookSecretFile := flags.String("github-webhook-secret-file", "", "optional private GitHub webhook secret file; enables signed observation hints")
	mergeGateConfigPath := flags.String("merge-gate-config", "", "optional private GitHub App configuration for the review merge gate")
	historyEnabled := flags.Bool("history-collection", false, "enable explicitly requested GitHub history collection")
	cliParallel := flags.Int("review-cli-parallel", 2, "most CLI reviews one provider account may run at once (1-16); the observed allowance can lower it")
	queueSortingWrites := flags.Bool("queue-sorting-writes", false, "allow project sorting writes only after compatible backup and rollback readers are qualified")
	cadenceShadow := flags.Bool("lifecycle-cadence-shadow", false, "enable bounded aggregate lifecycle diagnostics; does not change observation cadence")
	batchMetadata := flags.Bool("lifecycle-metadata-batching", false, "pair naturally due source metadata reads; preserves polling cadence and CI authority")
	batchCIWitnesses := flags.Bool("lifecycle-ci-batching", false, "batch same-phase CI witnesses for existing periodic cohorts; preserves polling cadence")
	qualifyMetadataPair := flags.Bool("lifecycle-metadata-qualification", false, "one bounded natural-cohort metadata compatibility diagnostic per account; does not enable metadata batching")
	qualifyCIBatching := flags.Bool("lifecycle-ci-batching-qualification", false, "one bounded natural-cohort compatibility diagnostic per account; does not enable batching")
	reviewCatalog := flags.String("review-catalog", "", "optional private native CLI capability catalog")
	backupDestination := flags.String("backup-destination", "", "explicit managed backup root")
	backupInterval := flags.Duration("backup-interval", 0, "managed backup interval, 1m through 720h")
	backupPhaseLease := flags.String("backup-phase-lease", "", "preprovisioned shared backup storage phase lease file")
	backupMaxBytes := flags.Int64("backup-max-bytes", 0, "retained managed backup byte budget; default 5 GiB")
	backupKeep := flags.Int("backup-keep", 0, "managed verified bundles to retain, 1 through 1000")
	var backupHealthFiles server.BackupHealthFiles
	flags.Var(&backupHealthFiles, "backup-offsite-health-file", "optional redacted offsite status file (repeatable, maximum eight)")
	restoreProofFile := flags.String("restore-proof-health-file", "", "optional redacted restore-proof result file written by the host restore-proof unit")
	healthPushFile := flags.String("health-push-url-file", "", "optional private file holding one https ntfy topic URL for critical instance health pushes")
	clientBundleDir := flags.String("client-bundles", clientbundle.DefaultDirectory, "directory holding the client bundles this service offers to its users' machines; a missing directory offers none")
	retentionInterval := flags.Duration("retention-interval", retention.DefaultInterval, "database history maintenance interval; 0 disables maintenance")
	retentionDryRun := flags.Bool("retention-dry-run", false, "report eligible database history without pruning or incremental reclamation")
	retentionReviewHistory := flags.Duration("retention-review-history", retention.DefaultHistory, "review history horizon (default 720h)")
	retentionJobHistory := flags.Duration("retention-job-history", retention.DefaultHistory, "job and note history horizon (default 720h)")
	retentionReceipts := flags.Duration("retention-receipts", retention.DefaultHistory, "idempotency receipt horizon (default 720h)")
	retentionDiagnostics := flags.Duration("retention-diagnostics", retention.DefaultDiagnostics, "review diagnostic history horizon (default 336h)")
	retentionReviewInternals := flags.Duration("retention-review-internals", retention.DefaultReviewInternals, "how long raw review internals of a closed PR are kept after it closed and the review finished (default 2160h)")
	backupTimeout := flags.Duration("backup-timeout", 0, "managed attempt deadline, default 5m and maximum 24h")
	schemaMigrationTimeout := flags.String("schema-migration-timeout", core.DefaultSchemaMigrationTimeout.String(), "startup deadline per domain schema including backfill, positive and at most 24h (does not change live write deadlines)")
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	// Keep recent log and diagnostic lines in memory so a controller_fault
	// report can quote the ones that match it (instance health triage).
	teeLogsOnce.Do(func() { log.SetOutput(io.MultiWriter(log.Writer(), logring.Default)) })
	stderr = io.MultiWriter(stderr, logring.Default)
	if flags.NArg() != 0 || *dataDir == "" || !loopback(*listen) {
		diagnostic(stderr, "configuration_invalid", "Provide --data-dir and a loopback --listen address.")
		return 2
	}
	if *proxyListen != "" && !validProxyListen(*proxyListen) {
		diagnostic(stderr, "configuration_invalid", "--proxy-listen needs an IP address that is not loopback, and a port.")
		return 2
	}
	if err := remoteMCP.Validate(); err != nil {
		diagnostic(stderr, "configuration_invalid", err.Error())
		return 2
	}
	if err := pagePictures.Validate(); err != nil {
		diagnostic(stderr, "configuration_invalid", err.Error())
		return 2
	}
	if *cliParallel < 1 || *cliParallel > 16 {
		diagnostic(stderr, "configuration_invalid", "Use a --review-cli-parallel value from 1 through 16.")
		return 2
	}
	retentionConfig := retention.Config{Interval: *retentionInterval, DryRun: *retentionDryRun, ReviewHistory: *retentionReviewHistory, JobHistory: *retentionJobHistory, Receipts: *retentionReceipts, Diagnostics: *retentionDiagnostics, ReviewInternals: *retentionReviewInternals, PhaseLease: *backupPhaseLease}
	if err := retentionConfig.Validate(); err != nil {
		diagnosticError(stderr, err)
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
	flags.Visit(func(f *flag.Flag) { providedBackupFlags[f.Name] = true })
	hasSchedule := providedBackupFlags["backup-destination"] || providedBackupFlags["backup-interval"] || providedBackupFlags["backup-keep"]
	if providedBackupFlags["backup-phase-lease"] && (!hasSchedule || *backupPhaseLease == "") || hasSchedule && (!providedBackupFlags["backup-destination"] || !providedBackupFlags["backup-interval"] || !providedBackupFlags["backup-keep"] || *backupDestination == "" || *backupInterval <= 0 || *backupKeep <= 0) || providedBackupFlags["backup-timeout"] && (!hasSchedule || *backupTimeout <= 0) || providedBackupFlags["backup-max-bytes"] && (!hasSchedule || *backupMaxBytes <= 0) {
		diagnostic(stderr, "configuration_invalid", "Configure --backup-destination, --backup-interval and --backup-keep together; --backup-timeout and --backup-max-bytes require a schedule and positive values.")
		return 2
	}
	schedule, err := backup.ValidateScheduleConfig(*dataDir, backup.ScheduleConfig{PhaseLease: *backupPhaseLease, Destination: *backupDestination, Interval: *backupInterval, Keep: *backupKeep, Timeout: *backupTimeout, MaxBytes: *backupMaxBytes})
	if err != nil {
		diagnosticError(stderr, err)
		return 2
	}
	if err := backup.CheckDataDirectory(*dataDir); err != nil {
		diagnosticError(stderr, err)
		return 3
	}
	address := *listen
	if host, port, _ := net.SplitHostPort(address); host == "localhost" {
		address = net.JoinHostPort("127.0.0.1", port)
	}
	// Zero-gap handover (docs/hosting.md#zero-gap-handover): bind first and
	// hold requests in the gate, check what can be checked read-only beside a
	// running predecessor, report ready, then wait for the daemon lock before
	// opening the database. Nothing is served until every startup step passes.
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
	var proxyListener net.Listener
	if *proxyListen != "" {
		proxyListener, err = listenConfig.Listen(ctx, "tcp", *proxyListen)
		if err != nil {
			diagnostic(stderr, "listen_failed", "The --proxy-listen address could not be opened.")
			return 3
		}
		defer proxyListener.Close()
	}
	gate := newHandoverGate(handoverHold)
	srv := newHTTPServer(ctx, limitProxyBodies(gate))
	done := make(chan error, 2)
	go func() { done <- srv.Serve(listener) }()
	if proxyListener != nil {
		go func() { done <- srv.Serve(proxyListener) }()
	}
	defer srv.Close()
	sourceValidated, validateAfterServing := false, false
	heldLock := func() {}
	var shutdown shutdownTimes
	if _, statErr := os.Lstat(filepath.Join(*dataDir, "firecontroller.sqlite")); statErr == nil && schedule.Destination != "" {
		// The full source scan is read-only, so it runs before the lock while
		// the predecessor still serves. An older schema can only be scanned
		// after this daemon migrates it; that scan runs once the daemon serves,
		// so it never lengthens the handover pause. Any other refusal repeats
		// after the lock, where startup refuses and records it.
		preflight, cancel := context.WithTimeout(ctx, 2*time.Minute)
		err = backup.ValidateSource(preflight, *dataDir)
		cancel()
		sourceValidated = err == nil
		validateAfterServing = errors.Is(err, backup.ErrSnapshotSchemaOutdated)
	}
	if daemonLockHeld(*dataDir) {
		// A predecessor still serves. Read the operator files now, as this
		// pod's own user through its own mounts: one it cannot use must stop
		// this daemon before the predecessor is stopped. They load for real
		// after the lock, where a daemon without a predecessor is refused.
		_, err = loadGitHubWebhookSecret(*githubWebhookSecretFile)
		if err == nil {
			_, err = reviewruntime.LoadCatalog(*reviewCatalog)
		}
		if err == nil {
			_, err = server.GitHubResolver(*tokenFile)
		}
		if err != nil {
			diagnosticError(stderr, err)
			return 3
		}
	}
	gate.standby()
	// The lock is taken just before the first database open: after the
	// predecessor exits, and after a new installation's credential checks.
	lockDaemon := func() error {
		lockWait := time.Now()
		releaseLock, waited, err := acquireDaemonLock(ctx, *dataDir)
		if err != nil {
			return err
		}
		if waited {
			log.Printf("INFO daemon handover lock acquired waited_ms=%d", time.Since(lockWait).Milliseconds())
		}
		heldLock = releaseLock
		return nil
	}
	// Existing restores must be fenced before reading any operator credential.
	// New installations still validate optional credentials before creating state.
	var store *core.Store
	var boot *instancehealth.Boot
	orderlyShutdown := false
	openAndRecordBoot := func(stage instancehealth.BootStage) error {
		if err := lockDaemon(); err != nil {
			return err
		}
		var openErr error
		store, openErr = openGuardedDaemonStore(ctx, *dataDir, storeOption)
		if openErr != nil {
			return openErr
		}
		boot, openErr = instancehealth.RecordBoot(ctx, store, time.Now(), stage)
		return openErr
	}
	// Registered before the worker joins below, so it runs after all of them.
	defer func() {
		// The daemon lock outlives the store.
		defer heldLock()
		defer shutdown.report()
		if store == nil {
			return
		}
		defer shutdown.phase("store_close")()
		defer store.Close()
		if orderlyShutdown && exitCode == 0 {
			if err := boot.CleanShutdown(ctx, time.Now()); err != nil {
				diagnosticError(stderr, err)
			}
		}
	}()
	_, existingErr := os.Lstat(filepath.Join(*dataDir, "firecontroller.sqlite"))
	if existingErr == nil {
		if err = openAndRecordBoot(instancehealth.BootConfiguration); err != nil {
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
	var pulls projectmap.PullCounts
	var historyProvider historycollect.Provider
	var historyFingerprint string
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
		counts, err := pullCountsProvider(*tokenFile, catalog)
		if err != nil {
			diagnosticError(stderr, err)
			return 3
		}
		if counts != nil {
			pulls = projectmap.NewPullCounts(pullCounts(counts))
		}
		if *historyEnabled {
			historyProvider, historyFingerprint, err = server.GitHubHistoryReader(*tokenFile)
			if err != nil {
				diagnosticError(stderr, err)
				return 3
			}
		}
	}
	if store == nil {
		err = openAndRecordBoot(instancehealth.BootSchemas)
	} else {
		err = boot.SetStage(ctx, instancehealth.BootSchemas)
	}
	if err != nil {
		diagnosticError(stderr, err)
		return 3
	}
	if err = ensureDaemonSchemas(ctx, store); err != nil {
		diagnosticError(stderr, err)
		return 3
	}
	clientBundles, err := clientbundle.Load(*clientBundleDir)
	if err != nil {
		// Clients keep what they have; the service itself is unaffected.
		diagnostic(stderr, "client_bundles_unavailable", "The client bundles beside this service could not be used: "+err.Error())
	}
	if err = store.RecordRelease(ctx, clientBundles.Release()); err != nil {
		diagnosticError(stderr, err)
		return 3
	}
	if err = boot.SetStage(ctx, instancehealth.BootBackups); err != nil {
		diagnosticError(stderr, err)
		return 3
	}
	// Three minutes of an hourly schedule; a shorter schedule waits less.
	managerOptions := []backup.ManagerOption{backup.WithStartupGrace(min(3*time.Minute, schedule.Interval/20))}
	if sourceValidated || validateAfterServing {
		managerOptions = append(managerOptions, backup.WithSourceValidated())
	}
	backupManager, err := backup.NewManager(store, *dataDir, schedule, managerOptions...)
	if err != nil {
		diagnosticError(stderr, err)
		return 3
	}
	if err = boot.SetStage(ctx, instancehealth.BootService); err != nil {
		diagnosticError(stderr, err)
		return 3
	}
	resultWaitLifetime, cancelOperationWaits := context.WithCancel(ctx)
	defer cancelOperationWaits()
	execution, drivers, caches, err := buildReviewExecution(store, *dataDir, catalog, reviewexec.WithResultWaitLifetime(resultWaitLifetime), reviewexec.WithQueueSortingWrites(*queueSortingWrites), reviewexec.WithCLIParallelLimit(*cliParallel))
	if err != nil {
		diagnosticError(stderr, err)
		return 3
	}
	// Registered before the review worker joins, so the final snapshot is
	// written after they settle and holds their last responses.
	cacheSaves, stopCacheSaves := context.WithCancel(context.Background())
	cacheSavesDone := make(chan struct{})
	go func() { defer close(cacheSavesDone); caches.run(cacheSaves) }()
	defer func() {
		defer shutdown.phase("cache_save")()
		stopCacheSaves()
		<-cacheSavesDone
	}()
	collection, err := historycollect.New(store, historyProvider, historyFingerprint, historycollect.WithWaitLifetime(resultWaitLifetime))
	if err != nil {
		diagnosticError(stderr, err)
		return 3
	}
	var hook http.Handler
	var refusedWebhooks func() uint64
	if len(webhookSecret) > 0 {
		handler, err := githubhook.New(webhookSecret, execution.QueueGitHubHint)
		if err != nil {
			diagnostic(stderr, "configuration_invalid", "The GitHub webhook configuration is invalid.")
			return 3
		}
		hook, refusedWebhooks = handler, handler.Refused
	}
	var pusher *instancehealth.Pusher
	if *healthPushFile != "" {
		if pusher, err = instancehealth.LoadPusher(*healthPushFile); err != nil {
			diagnostic(stderr, "configuration_invalid", "The --health-push-url-file must be an owner-private file holding one https URL.")
			return 2
		}
	}
	if *restoreProofFile != "" && backuphealth.ValidateFiles([]string{*restoreProofFile}) != nil {
		diagnostic(stderr, "configuration_invalid", "The --restore-proof-health-file must be a clean absolute path.")
		return 2
	}
	var alive *instancehealth.Alive
	if *healthPushFile != "" {
		// Optional: the outside monitor's ping URL, beside the phone topic's.
		path := filepath.Join(filepath.Dir(*healthPushFile), "health-alive.url")
		if _, statErr := os.Lstat(path); !errors.Is(statErr, os.ErrNotExist) {
			readyURL := ""
			if remoteMCP.Origin != "" {
				readyURL = remoteMCP.Origin + "/readyz"
			}
			if alive, err = instancehealth.LoadAlive(path, readyURL); err != nil {
				diagnostic(stderr, "configuration_invalid", "health-alive.url, beside the --health-push-url-file, must be an owner-private file holding one https URL.")
				return 2
			}
		}
	}
	var deployWaitFile, keyCopyFile string
	if *restoreProofFile != "" {
		deployWaitFile = filepath.Join(filepath.Dir(*restoreProofFile), "deploy-wait.json")
		keyCopyFile = filepath.Join(filepath.Dir(*restoreProofFile), "backup-key.json")
	}
	monitor := instancehealth.New(store, instancehealth.Config{DataDir: *dataDir, OffsiteFiles: backupHealthFiles, RestoreProofFile: *restoreProofFile, DeployWaitFile: deployWaitFile, KeyCopyFile: keyCopyFile, Alive: alive, LocalBackup: backup.ReadHealthRecord, Pusher: pusher, BranchCI: branchCIReaders(execution, drivers), UnreadableRecords: execution.ReportUnreadable, RefusedWebhooks: refusedWebhooks, Report: func(err error) { diagnosticError(stderr, err) }})
	questions := jobs.NewQuestionPusher(store, nil, func(err error) { diagnosticError(stderr, err) })
	if err = boot.ReportPrevious(ctx); err != nil {
		diagnosticError(stderr, err)
		return 3
	}
	index := search.New(store, *dataDir)
	pictureListener, err := pagePictures.Listen(*dataDir)
	if err != nil {
		diagnostic(stderr, "page_pictures_socket_failed", err.Error())
	}
	if pictureListener != nil {
		defer pictureListener.Close()
		// Pictures are optional: losing this listener never stops the daemon.
		go func() {
			if err := srv.Serve(pictureListener); err != nil && !errors.Is(err, http.ErrServerClosed) {
				diagnostic(stderr, "page_pictures_socket_failed", err.Error())
			}
		}()
	}
	if warning := pagePictures.Warning(); warning != "" {
		diagnostic(stderr, pagepicturemodel.CodeUnprotected, warning)
	}
	mux := newDaemonRoutes(ctx, store, execution, collection, hook, monitor, questions, clientBundles, index, pagePictures, pulls, publicRepository(resolver), server.WithRepositoryResolver(resolver), server.WithBrowser(webui.Handler(publicsite.New(store, nil).PageText)), server.WithBackupHealthFiles(backupHealthFiles), server.WithBackupHealthReader(backup.ReadHealthRecord), server.WithBackupRestoreProofFile(*restoreProofFile))
	if remoteMCP.Origin != "" {
		remoteMCP.WakeResult = func(ctx context.Context, project, worker, detail string) error {
			return instancehealth.ObserveWake(ctx, store, project, worker, detail)
		}
		handler, closeRemote, err := mcpadapter.NewRemoteHandler(ctx, store, remoteMCP, listener.Addr().String())
		if err != nil {
			diagnostic(stderr, "configuration_invalid", err.Error())
			return 2
		}
		defer closeRemote()
		mux.Handle("/mcp", handler)
		oauth.New(store, remoteMCP.Origin).Register(mux)
	}
	reviewCtx, cancelReviews := context.WithCancel(ctx)
	var reviewDone <-chan error
	if !recovery.ProvidersHeld {
		reviewDone, err = startReviewWorkers(reviewCtx, execution, drivers, stderr, reviewexec.LifecycleSyncOptions{StatePath: filepath.Join(*dataDir, "lifecycle-state", "schedule.gob"), WebhookHints: len(webhookSecret) > 0, CadenceShadow: *cadenceShadow, BatchMetadata: *batchMetadata, QualifyMetadataPair: *qualifyMetadataPair, BatchCIWitnesses: *batchCIWitnesses, QualifyCIBatching: *qualifyCIBatching})
	}
	var namedCIWatchesDone <-chan struct{}
	if err == nil && !recovery.ProvidersHeld {
		namedCIWatchesDone = execution.StartNamedCIWatchSweep(reviewCtx, func(err error) { diagnosticError(stderr, err) })
	}

	defer func() {
		cancelReviews()
		if namedCIWatchesDone != nil {
			stop := shutdown.phase("named_ci_watches")
			select {
			case <-namedCIWatchesDone:
			case <-time.After(45 * time.Second):
				diagnostic(stderr, "shutdown_failed", "Named CI watch observation did not stop within the shutdown budget.")
				exitCode = 3
			}
			stop()
		}

		if reviewDone == nil {
			return
		}
		defer shutdown.phase("review_workers")()
		select {
		case reviewErr := <-reviewDone:
			if reviewErr != nil {
				diagnosticError(stderr, reviewErr)
				exitCode = 3
			}
		case <-time.After(40 * time.Second):
			diagnostic(stderr, "shutdown_failed", "Native review workers did not settle within the shutdown budget; inspect retained evidence before restarting.")
			exitCode = 3
		}
	}()
	if err != nil {
		cancelReviews()
		diagnosticError(stderr, err)
		return 3
	}
	mergeGateDone := startMergeGate(reviewCtx, mergeGate, execution, drivers, stderr)
	var autoEnrollDone <-chan struct{}
	if !recovery.ProvidersHeld {
		autoEnrollDone = startAutoEnroll(reviewCtx, execution, drivers, stderr)
	}
	defer func() {
		defer shutdown.phase("merge_gate")()
		cancelReviews()
		if autoEnrollDone != nil {
			select {
			case <-autoEnrollDone:
			case <-time.After(12 * time.Second):
				diagnostic(stderr, "shutdown_failed", "Automatic PR enrollment did not settle within the shutdown budget.")
				exitCode = 3
			}
		}
		if mergeGateDone != nil {
			select {
			case <-mergeGateDone:
			case <-time.After(12 * time.Second):
				diagnostic(stderr, "shutdown_failed", "The GitHub merge gate did not settle within the shutdown budget.")
				exitCode = 3
			}
		}
	}()
	var retentionDone <-chan struct{}
	if !recovery.ProvidersHeld {
		retentionDone = retention.Run(reviewCtx, store, maintenance.Passes(store, *dataDir, retentionConfig), func(report retention.Report) {
			_ = json.NewEncoder(stderr).Encode(struct {
				Event        string `json:"event"`
				FailurePhase string `json:"failure_phase,omitempty"`
				FailureClass string `json:"failure_class,omitempty"`
				retention.Report
			}{Event: "retention_pass", FailurePhase: report.HistoryFailurePhase, FailureClass: report.HistoryFailureClass, Report: report})
		}, func(err error) {
			diagnostic(stderr, "retention_unavailable", "Database retention could not acquire the configured backup phase lease.")
		})
	}
	defer func() {
		defer shutdown.phase("retention")()
		cancelReviews()
		if retentionDone != nil {
			select {
			case <-retentionDone:
			case <-time.After(12 * time.Second):
				diagnostic(stderr, "shutdown_failed", "Database retention did not settle within the shutdown budget.")
				exitCode = 3
			}
		}
	}()
	backupDone := startBackupWorker(reviewCtx, backupManager, schedule.Destination != "", func(err error) { diagnosticError(stderr, err) })
	defer func() {
		defer shutdown.phase("backup_worker")()
		cancelReviews()
		if err := waitBackupWorker(backupDone, 12*time.Second); err != nil {
			diagnosticError(stderr, err)
			exitCode = 3
		}
	}()
	healthDone := monitor.Run(reviewCtx)
	defer func() {
		defer shutdown.phase("health_monitor")()
		cancelReviews()
		select {
		case <-healthDone:
		case <-time.After(12 * time.Second):
			diagnostic(stderr, "shutdown_failed", "The instance health monitor did not settle within the shutdown budget.")
			exitCode = 3
		}
	}()
	var collectionDone <-chan error
	if historyProvider != nil {
		collectionDone, err = collection.Run(reviewCtx)
		if err != nil {
			diagnosticError(stderr, err)
			return 3
		}
	}
	defer func() {
		defer shutdown.phase("history_collection")()
		cancelReviews()
		if collectionDone == nil {
			return
		}
		select {
		case err := <-collectionDone:
			if err != nil {
				diagnosticError(stderr, err)
				exitCode = 3
			}
		case <-time.After(12 * time.Second):
			diagnostic(stderr, "shutdown_failed", "History collection did not settle within the shutdown budget.")
			exitCode = 3
		}
	}()
	questionsDone := questions.Run(reviewCtx)
	defer func() {
		defer shutdown.phase("question_pushes")()
		cancelReviews()
		select {
		case <-questionsDone:
		case <-time.After(12 * time.Second):
			diagnostic(stderr, "shutdown_failed", "The question notifications did not settle within the shutdown budget.")
			exitCode = 3
		}
	}()
	commandsDone := jobs.NewCommandDeadlines(store, refreshJobPublication, func(err error) { diagnosticError(stderr, err) }).Run(reviewCtx)
	defer func() {
		defer shutdown.phase("command_deadlines")()
		cancelReviews()
		select {
		case <-commandsDone:
		case <-time.After(12 * time.Second):
			diagnostic(stderr, "shutdown_failed", "The command time limits did not settle within the shutdown budget.")
			exitCode = 3
		}
	}()
	indexDone := index.Run(reviewCtx)
	defer func() {
		defer shutdown.phase("search_index")()
		cancelReviews()
		select {
		case <-indexDone:
		case <-time.After(12 * time.Second):
			diagnostic(stderr, "shutdown_failed", "The search index did not settle within the shutdown budget.")
			exitCode = 3
		}
	}()
	// Online backfills start only once every schema and worker is ready, so a
	// large retained history never holds startup (docs/hosting.md#online-backfills).
	backfillsDone := store.RunBackfills(reviewCtx, daemonBackfills(), backfillReporter(stderr))
	defer func() {
		defer shutdown.phase("backfills")()
		cancelReviews()
		select {
		case <-backfillsDone:
		case <-time.After(12 * time.Second):
			diagnostic(stderr, "shutdown_failed", "Online backfills did not settle within the shutdown budget.")
			exitCode = 3
		}
	}()
	// Ensure result collectors detach before the worker and HTTP shutdown waits
	// on every exit path, while ordinary in-flight mutations keep draining.
	defer cancelOperationWaits()
	if err = boot.SetStage(ctx, instancehealth.BootServing); err != nil {
		diagnosticError(stderr, err)
		return 3
	}
	gate.open(core.CompressJSON(mux))
	sourceRefused := make(chan error, 1)
	if validateAfterServing {
		go func() {
			check, cancel := context.WithTimeout(reviewCtx, 2*time.Minute)
			defer cancel()
			if err := backup.ValidateSource(check, *dataDir); err != nil && reviewCtx.Err() == nil {
				sourceRefused <- err
			}
		}()
	}
	_ = json.NewEncoder(stdout).Encode(map[string]string{"event": "listening", "address": listener.Addr().String(), "instance_id": store.InstanceID()})
	startLoopbackProfiler()
	select {
	case err := <-done:
		if !errors.Is(err, http.ErrServerClosed) {
			diagnostic(stderr, "serve_failed", "The HTTP service stopped unexpectedly.")
			return 3
		}
	case <-ctx.Done():
		shutdown.begin()
		cancelOperationWaits()
		stopHTTP := shutdown.phase("http")
		err = shutdownHTTPServer(srv, 5*time.Second)
		stopHTTP()
		if err != nil {
			diagnostic(stderr, "shutdown_failed", "The HTTP service required forced shutdown.")
			return 3
		}
		<-done
	case refusal := <-sourceRefused:
		// The migrated source failed the check startup would have refused on.
		cancelOperationWaits()
		cancelReviews()
		_ = shutdownHTTPServer(srv, 5*time.Second)
		<-done
		diagnosticError(stderr, refusal)
		return 3
	case backupErr := <-backupDone:
		cancelOperationWaits()
		cancelReviews()
		shutdownErr := shutdownHTTPServer(srv, 5*time.Second)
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
		shutdownErr := shutdownHTTPServer(srv, 5*time.Second)
		<-done
		if reviewErr != nil {
			diagnosticError(stderr, reviewErr)
			return 3
		}
		if shutdownErr != nil || ctx.Err() == nil {
			diagnostic(stderr, "review_execution_stopped", "The native review supervisor stopped unexpectedly.")
			return 3
		}
	case collectionErr := <-collectionDone:
		cancelOperationWaits()
		cancelReviews()
		shutdownErr := shutdownHTTPServer(srv, 5*time.Second)
		<-done
		if collectionErr != nil {
			diagnosticError(stderr, collectionErr)
			return 3
		}
		if shutdownErr != nil {
			diagnostic(stderr, "shutdown_failed", "The HTTP service required forced shutdown.")
			return 3
		}
		if ctx.Err() == nil {
			diagnostic(stderr, "history_collection_stopped", "The history collection worker stopped unexpectedly.")
			return 3
		}
	}
	orderlyShutdown = true
	return 0
}

func refreshJobPublication(ctx context.Context, tx *sql.Tx, project, job string) error {
	return publicsite.RefreshForJob(ctx, tx, project, job, reviews.PublicSiteReviewFacts)
}

// newDaemonRoutes is the shared production composition, also exercised without
// listeners, background workers, provider credentials or provider calls in tests.
func newDaemonRoutes(ctx context.Context, store *core.Store, execution *reviewexec.Engine, collection *historycollect.Engine, hook http.Handler, monitor *instancehealth.Monitor, questions *jobs.QuestionPusher, clientBundles *clientbundle.Catalog, index *search.Index, pagePictures pagepicture.Config, pulls projectmap.PullCounts, repository publicview.RepositoryPublic, options ...server.Option) *apiroutes.Recorder {
	mux := apiroutes.New()
	server.Register(mux, store, options...)
	apiroutes.RegisterIndex(mux, store)
	jobs.Register(mux, store, jobs.WithPublicProjection(refreshJobPublication), jobs.WithBlockerCondition(instancehealth.UpdateJobBlocker), jobs.WithQuestionPusher(questions))
	projectmap.Register(mux, store, pulls)
	tracking.Register(mux, store)
	presentation.Register(mux, store)
	settingStores := append(execution.SettingStores(), instancehealth.SettingStores()...)
	opvars.Register(mux, store, settingStores...)
	workstyle.Register(mux, store, execution, opvars.NewProjectSettings(store, settingStores...))
	inbox.Register(mux, store)
	pagepicture.Register(mux, store, pagePictures, ctx)
	coordimport.Register(mux, store)
	index.Register(mux)
	instancehealth.Register(mux, store, monitor)
	clientbundle.Register(mux, store, clientBundles, ctx)
	reviews.Register(mux, store, reviews.Readers{Health: execution.ObservationHealth, ChangedLines: execution.ChangedLines})
	for _, path := range []string{"/about", "/privacy", "/backup-info.css"} {
		mux.Handle(path, webui.BackupInfoHandler())
	}
	publicsite.New(store, reviews.PublicSiteReviewFacts).Register(mux, ctx)
	execution.Register(mux)
	if hook != nil {
		apiroutes.Private(mux).Handle("POST /api/v1/hooks/github", hook)
	}
	collection.Register(mux)
	server.RegisterMessageStream(mux, store, ctx)
	server.RegisterProjectStream(mux, store, ctx)
	publicview.New(store, mux, repository).Register(mux)
	return mux
}

// publicRepository asks GitHub whether anyone can read a repository. Without a
// resolver nobody can say so, and visitors get no PR pages.
func publicRepository(resolver server.RepositoryResolver) publicview.RepositoryPublic {
	if resolver == nil {
		return nil
	}
	return func(ctx context.Context, repository string) (int64, bool, error) {
		identity, err := resolver(ctx, repository)
		return identity.ID, identity.Public, err
	}
}

// pullCountsProvider picks the login for the Project page's counts, because
// GitHub answers them only with one: the token file, else the review catalog's
// first login. It is nil without either.
func pullCountsProvider(tokenFile string, catalog reviewruntime.Catalog) (*reviewprovider.GitHub, error) {
	if tokenFile != "" {
		provider, _, err := server.GitHubHistoryReader(tokenFile)
		return provider, err
	}
	for _, capability := range catalog.Capabilities {
		if token := capability.GitHubCredential(); token != "" {
			provider, err := reviewprovider.NewGitHub(token)
			if err != nil {
				return nil, err
			}
			provider.SetQuotaTelemetry(reviewprovider.NewGitHubQuota())
			return provider, nil
		}
	}
	return nil, nil
}

// pullCounts reads the Project page's counts from GitHub.
func pullCounts(provider *reviewprovider.GitHub) projectmap.ReadPulls {
	return func(ctx context.Context, repository string, now time.Time) (int64, projectmap.Pulls, error) {
		found, err := provider.PullCounts(ctx, repository, now)
		if err != nil {
			return 0, projectmap.Pulls{}, err
		}
		out := projectmap.Pulls{Open: found.Open, Merged: found.Merged, MergedMonth: found.Month, Weeks: make([]projectmap.PullWeek, len(found.Weeks))}
		if !found.FirstMergeAt.IsZero() {
			out.FirstMergeAt = found.FirstMergeAt.Format(time.RFC3339)
		}
		for i, week := range found.Weeks {
			out.Weeks[i] = projectmap.PullWeek{Monday: week.Monday.Format(time.DateOnly), Merged: week.Merged}
		}
		return found.RepositoryID, out, nil
	}
}

func validateLoopbackListener(listener net.Listener) bool {
	address, ok := listener.Addr().(*net.TCPAddr)
	if ok && address != nil && address.IP.IsLoopback() {
		return true
	}
	_ = listener.Close()
	return false
}

type connectionKey struct{}

func newHTTPServer(signalContext context.Context, handler http.Handler) *http.Server {
	srv := &http.Server{Handler: handler, BaseContext: func(net.Listener) context.Context { return context.WithoutCancel(signalContext) }, ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 10 * time.Second, WriteTimeout: 10 * time.Second, IdleTimeout: 30 * time.Second, MaxHeaderBytes: 16 << 10}
	// Shutdown waits five seconds for a connection that never sent a request,
	// such as a browser's spare one, which is our whole deadline. Close those a
	// second into the stop: long enough for a request already on its way.
	var unused sync.Map
	// Go keeps serving a connection whose context was canceled, by a passed read
	// deadline for example, and every later request on it starts canceled. A
	// proxy reuses its connections, so close such a one after its response.
	var canceled sync.Map
	replies := wholeReplies(handler)
	srv.ConnContext = func(ctx context.Context, conn net.Conn) context.Context {
		return context.WithValue(ctx, connectionKey{}, conn)
	}
	srv.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		replies.ServeHTTP(w, r)
		if r.Context().Err() != nil {
			canceled.Store(r.Context().Value(connectionKey{}), nil)
		}
	})
	srv.ConnState = func(conn net.Conn, state http.ConnState) {
		if state == http.StateIdle || state == http.StateClosed {
			if _, found := canceled.LoadAndDelete(conn); found && state == http.StateIdle {
				_ = conn.Close()
			}
		}
		if state == http.StateNew {
			unused.Store(conn, nil)
		} else {
			unused.Delete(conn)
		}
	}
	srv.RegisterOnShutdown(func() {
		time.Sleep(time.Second)
		unused.Range(func(conn, _ any) bool {
			_ = conn.(net.Conn).Close()
			return true
		})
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
	return validPort(port) && (host == "localhost" || net.ParseIP(host).IsLoopback())
}

func validPort(port string) bool {
	n, err := strconv.Atoi(port)
	return err == nil && n >= 0 && n <= 65535
}
func diagnostic(w io.Writer, code, message string) {
	_ = json.NewEncoder(w).Encode(map[string]any{"error": map[string]string{"code": code, "message": message}})
}
func diagnosticError(w io.Writer, err error) {
	var failure *core.Error
	if errors.As(err, &failure) {
		if details := safePersistenceDetails(failure); len(details) != 0 {
			_ = json.NewEncoder(w).Encode(map[string]any{"error": map[string]any{"code": failure.Code, "message": failure.Message, "details": details}})
		} else {
			diagnostic(w, failure.Code, failure.Message)
		}
	} else {
		diagnostic(w, "internal_error", "The service could not be started.")
	}
}

var persistenceOperationID = regexp.MustCompile(`^review_operation_[0-9a-f]{32}$`)
var persistenceAttemptID = regexp.MustCompile(`^review_attempt_[0-9a-f]{32}$`)

func safePersistenceDetails(failure *core.Error) map[string]string {
	if failure.Code != "review_persistence_failed" {
		return nil
	}
	details, ok := failure.Details.(map[string]string)
	if !ok {
		return nil
	}
	safe := make(map[string]string)
	switch value := details["stage"]; value {
	case "pending_read", "attempt_start", "configuration_read", "cooldown_schedule", "admission", "outcome_write":
		safe["stage"] = value
	}
	switch value := details["cause"]; value {
	case "other", "overloaded", "storage_unavailable", "review_conflict", "validation_failed", "not_found", "review_held", "review_projection_missing":
		safe["cause"] = value
	}
	if value := details["operation_id"]; persistenceOperationID.MatchString(value) {
		safe["operation_id"] = value
	}
	if value := details["attempt_id"]; persistenceAttemptID.MatchString(value) {
		safe["attempt_id"] = value
	}
	return safe
}
