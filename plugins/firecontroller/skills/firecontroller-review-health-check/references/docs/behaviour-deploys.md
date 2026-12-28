# Deploys and backups decisions

[Behaviour register](behaviour-register.md)

## B09 Every controller fault carries a plain-lookup triage bundle

- **Rule:** a `controller_fault` report shows, on its health issue and in its alert, GitHub's and CodeRabbit's last answers for that PR, deploys in the last 24 hours, the same fault earlier this week, matching log lines and a one-line likely cause. Plain lookups only, no AI.
- **Why:** each fault otherwise started with the same manual digging.
- **Origin:** e2ffc953 (11 Dec 2026).
- **Pinned by:** `internal/instancehealth/instancehealth_test.go`: `TestControllerFaultReachesOperatorsFromAnyProject`.

## B22 Restore proof and offsite batch wait for each other

- **Rule.** The second service waits before allocating scratch and gets its full active-run budget afterward. A running proof or a batch queued behind it leaves deploy free to take its existing locks and prune helper releases.
- **Why.** Restore scratch and offsite staging use the same volume. Their overlap can consume the batch's required headroom before any destination receives a backup.
- **Origin.** 12 Dec 2026 offsite headroom failure.
- **Pinned by.** `test_proof_waits_for_batch_before_allocating_scratch` and `test_batch_waits_for_proof_but_deploy_can_switch_and_prune` in `tools/restore-proof/test_restore_proof.py`.

## B28 Schema changes make a fresh managed backup due at startup

- **Rule.** A schema version mismatch in the newest retained managed bundle advances the [local schedule](backups.md#managed-scheduling-and-retention) to startup. The [offsite batch](offsite-backups.md#coordinated-destinations) reports `waiting_for_backup` when version mismatch prevents it from selecting a new source.
- **Why.** A schema-changing deploy can leave the newest local bundle incompatible until the next scheduled snapshot.
- **Pinned by.** `TestManagedRestartAdvancesDueTimeForRetainedSchemaChange` and `TestBatchSkipsStaleSchemaUntilFreshBackupArrives`.

## B33 Derived-data backfills run online after startup

- **Rule:** a schema step adds schema and a pending marker only. Filling derived data for existing rows runs after the daemon serves, in short resumable batches that share the writer with live traffic, and readers fall back to the source rows for keys not yet covered. Startup refuses a pending backfill the binary does not know.
- **Separate comparison-schema contract:** installing or repairing the comparison ledger runs its backfill in one exclusive startup transaction under the [per-domain migration budget](hosting.md#startup-schema-migrations). A failed retry starts the domain from the beginning; it cannot resume a partial result. See [the comparison ledger contract](reviews.md).
- **Why:** a migration that walked all review history took ~9 minutes on 4 Dec 2026, overran the pod's 30 s per-domain startup deadline and caused an outage that rollback could not fix.
- **Origin:** this change (19 Dec 2026), job_771d4e59.
- **Pinned by:** `internal/core/backfill_test.go`: `TestBackfillLargeHistoryRunsOnlineAndReadsStayCorrect`, `TestBackfillResumesFromCursorAfterRestart`, `TestCheckBackfillsFailsClosedOnUnknownMarkers`; `cmd/fcd/migrate_test.go`: `TestMigrateRefusesUnknownPendingBackfill`.

## B34 Lock-capable deploys hand over without a gap

- **Rule:** when both images support the daemon lock, a deploy starts the new instance beside the old one. The new fcd holds requests, runs its read-only startup checks and reports ready, then waits for the daemon lock. The old fcd releases the lock when it exits, after a 1 s `preStop` while the ingress drops it. Requests reaching the successor are held for up to 30 s. If still waiting, they receive a retryable 503 with `Retry-After: 1`. Only one daemon ever has the database open ([zero-gap handover](hosting.md#zero-gap-handover)). A rollout whose target or running image lacks the lock uses `Recreate`, which stops the old instance before starting its replacement and can temporarily refuse requests. A schema change whose rehearsed migration exceeds 5 s is refused unless the operator accepts the pause.
- **Why:** the 19 Dec 2026 deploy had a 13 s gap of 502 and 503 responses while the old pod stopped and the new one started.
- **Origin:** the user, 19 Dec 2026, job_e64bf13a.
- **Pinned by:** `cmd/fcd/handover_test.go`: `TestSuccessorWaitsForDaemonLockAndServesHeldRequests`, `TestHandoverGateReportsReadyOnlyAfterPreflightAndHoldsRequests`; `tools/deploy/test_kubernetes.py`: `test_first_lock_image_rolls_by_recreate_then_enables_handover`, `test_handover_strategy_rolls_beside_the_old_pod_without_patching`, `test_rollback_to_an_image_without_the_lock_stops_the_old_pod_first`, `test_running_image_without_the_lock_is_never_run_beside`; `tools/deploy/test_deploy.py`: `test_slow_schema_change_refuses_before_helpers_or_rollout`; `cmd/fcd/handover_test.go`: `TestSchemaChangeValidatesSourceAfterServing`.

## B36 The next run settles interrupted recovery work

- **Rule:** a deploy, managed backup, retention pass or restore test first [settles what an interrupted run left](hosting.md#interrupted-backup-restore-test-and-deploy-work), from its record and the state it observes. An interruption alone never leaves a permanent hold or needs a flag asserting the outcome. Files it cannot identify are kept.
- **Why:** each interruption had its own partial fix. A failed registration stopped local backups for good, and a failed rollout paused offsite backups until someone reran the staged helper by hand.
- **Origin:** the user, 21 Dec 2026, job_ec945792.
- **Pinned by:** `internal/backup/managed_registration_test.go`: `TestManagedUnregisteredBundleIsRegisteredByTheNextAttempt`, `TestManagedInterruptedStagingIsDiscardedByTheNextAttempt`; `internal/backup/managed_retention_cancel_test.go`: `TestManagedRetentionInterruptedRemovalIsFinishedNextPass`; `tools/deploy/test_pending_recovery_handoff.py`; `tools/restore-proof/test_restore_proof.py`.

## B39 Alerts reach someone who can act, once

- **Rule:** the [alert rules](alerts.md#rules-for-a-new-alert) decide who is told. When a problem needs both an operator and a PR's owner, both are told what to do. While FireController is still retrying a stopped review by itself nobody is told, and one alert follows when the retries run out or do not run. An alert never disappears because its role is empty: the coordinator hears, then operations. So the last operator cannot retire, a retired coordinator's empty roles go to operations, an operator or hosted chat that cannot be woken raises an alert (at once on the phone for an operator), an overload reaches the phone after an hour, a quiet job goes to its assignee before its creator, and a review request dropped by a new head sends one message.
- **Why:** one failing review sent seven unread notices before its real alert, while several real faults reached nobody or only the chat that could not be woken.
- **Origin:** the user, 22 Dec 2026, job_642ea685.
- **Pinned by:** `internal/reviewexec/scheduling_cli_source_retry_test.go`: `TestAutomaticFaultStopRetriesUntilScheduleEnds`; `internal/reviewexec/stopped_notifications_test.go`: `TestStoppedNoticeQuietReasonsAndPreferences`; `internal/instancehealth`: `TestFaultStopAlertsOnlyForRealFaults`, `TestStaleExplicitRequestTellsItsRequesterOnce`, `TestInstanceHealthLifecycle`, `TestCPUWarningNeedsSustainedSaturation`, `TestOverloadRefusalsNeedTwoBusyChecks`, `TestJobQuietAndLaunchAttention`; `internal/inbox/roles_test.go`: `TestRolesRouteMessagesAndSurviveRetirement`; `internal/mcpadapter/remote_events_test.go`: `TestRemoteConnectorEvents`.

## B47 Deploy requests a safe stop for running backups

- **Rule.** A deploy that needs [backup custody](backups.md#coordinated-storage-phases) requests cooperative cancellation by default. A stopped backup records `cancelled_by_deploy` and keeps verified copies and its next scheduled run. Only when deploys have starved an offsite destination does deploy wait for the scheduled batch to try all destinations within its ordinary bounds. Deploy proceeds only after acquiring both custody locks.
- **Origin.** The user, 13 Dec 2026.
- **Pinned by.** `TestDeployCancelsOffsiteAtSafePoint`, `TestDeployCancelsManagedCreationAndKeepsPreviousSuccess` and `test_deploy_requests_cooperative_cancellation_before_bulk_receipt`.

## B80 The phone only gets alerts FireController knows about

- **Rule.** FireController sends every health alert to the operators' phone itself, records it, and [shows it](instance-health.md#phone-alerts) on the Health page and to agents. The one exception is the outside monitor's "site down", because FireController can't report that. The [signal that it is alive](instance-health.md#heartbeats) comes from the controller, after a full round of its own checks, and no other script alerts the phone.
- **Origin.** The user, 24 Dec 2026 (about ten alerts a day, most of them false, from a separate backup check that no agent could see). Asked for fewer separate pieces.
- **Pinned by.** `internal/instancehealth/phone_alerts_test.go`; `internal/instancehealth/instancehealth_test.go`: `TestBackupKeyCopyFailureOrSilenceOpensAnIssue`; `tools/recovery/test_backup_key.py`.

## B81 The backup key is stored beside the backups

- **Rule.** Offsite backups stay encrypted, and [their key and a restore note](offsite-backups.md#the-key-beside-the-backups) are kept beside them in every cloud, so one cloud account is enough to restore. The server's set-up files without secrets are kept there too. Its other secrets are not.
- **Origin.** The user, 23 Dec 2026 (never asked for encryption that could lock the backups, and preferred this to a mix of plain and encrypted copies).
- **Pinned by.** `tools/recovery/test_backup_key.py`.

## B90 Coordinators hear about an outage from the PC, once down and once back

- **Rule.** When FireController stops answering, the wake helper [tells the project coordinators itself](worker-wake.md#when-firecontroller-is-down), and tells them again when it is back. The helper's machine being offline is not an outage. It is off until a machine turns it on.
- **Origin.** The user, 5 Dec 2026 (the idea) and 22 Dec 2026 (approved building it). The time limit, who hears it and the wording were our choices.
- **Pinned by.** `tools/wake/outage_test.go`.

## B95 FireController watches the computers agents run on, and never kills anything

- **Rule.** The wake helper reports the health of the environment it runs in. When it gets short, FireController may only hold back new workers and send messages: it never stops a program or a chat. The coordinator hears every time what was seen, what was done and whether it helped. When readings stop, the user is alerted too. It starts in report-only mode, and turning the steps on needs the user's yes.
- **Why.** On 24 Dec 2026 the PC ran short of memory and every agent chat on it froze.
- **Origin.** The user, 24 Dec 2026 ("this sounds a bit dangerous to hide off stuff, especially if we're not sure it's going to behave well and might just start killing stuff without oversight"). The levels and timings were our choices.
- **Pinned by.** `internal/computers/record_test.go`: `TestReportOnlySaysWhatItWouldDoAndAsksNobody`, `TestStepsHoldAskAndCarryOn`, `TestStallCountsWhereMemoryIsShortOrWhenItLasts`; `internal/instancehealth/computers_test.go`: `TestComputerReadingsReportThenAct`, `TestQuietComputerAlertsTheUser`. See [computer health](computer-health.md).
