# Which version goes live?

## Invariants

- **TESTED** After waiting, deploy the newest develop that contains the requested commit. [test_after_the_wait_deploys_newest_develop_that_contains_this_one](../../../tools/deploy/test_deploy.py)
- **TESTED** Backup work and deployment take turns before bulk host writes. [test_backup_first_delays_initial_write_then_deploy_excludes_backup](../../../tools/deploy/test_deploy_custody.py)
- **TESTED** Draining lets current dispatch finish and preserves queued requests. [TestDeploymentDrainLetsCurrentDispatchFinishAndKeepsQueuedWork](../../../internal/reviewexec/deployment_drain_test.go)
- **TESTED** A failed rollout keeps the previous helper selected. [test_failed_rollout_keeps_old_helper_generation_and_never_activates_candidate](../../../tools/deploy/test_deploy.py)
- **UNTESTED** Confirmed crash-loop recovery can replace a failed candidate while the last working helper is still selected.

## From queue to verification

1. **Choose the build.** The [development path](../../releases.md#fast-pre-v1-development) starts with a clean, pushed develop checkout. The deployer joins the target host queue and refreshes the tip again under the local build lock. A queued deploy can finish early if the same or a newer containing build is ready with matching settings and a settled helper. An early exit skips local refresh.
2. **Prepare locally.** The machine lock protects local preparation. Other checks can use it during upload and rollout. The host queue still serializes deploys. The host excludes competing backup work and keeps that protection through cleanup, even if a transfer disconnects while a writer is still working.
3. **Rehearse before switching.** Copy the live database, keeping two predeploy copies by default. Run the migration, database check and startup validation on a copy. Stage the matching helper. Verify the candidate in isolation before draining dispatch on the serving instance. A [full backup](backups.md) also preserves the review captures.
4. **Replace the writer.** Keep one controller writer. By default the deployer waits up to ten minutes for local dispatch to finish. Queued requests and Hosted reviews already running at CodeRabbit do not extend that wait. If replacement is uncertain, do not assume the old writer can resume. Verify the running image, source, readiness and browser assets before selecting the new helper. A later client or wake-helper refresh failure can leave the server updated.

## Interrupted rollouts

A pending helper switch records the previous and candidate images. A retry must establish which one is running before switching helpers or admitting another release. An unavailable API alone cannot justify bypassing normal drain. Kubernetes must also confirm the controller crash loop. [test_only_confirmed_crashloop_with_unavailable_api_can_replace](../../../tools/deploy/test_kubernetes.py)

**VIOLATION**. Suppose the helper for release A is still selected, B is the pending release and Kubernetes already reports B. Confirmed crash-loop recovery clears the pending record while keeping A. The next rollout requires the selected helper to match B and refuses the replacement. See `tools/deploy/deploy_host.py:525–526,543–552,927–937,972–973`. [test_crashloop_recovery_clears_a_stale_hold_only_when_confirmed](../../../tools/deploy/test_deploy.py) checks clearing the hold alone.

See [hosting](../../hosting.md#one-command-deploy-and-its-settings), [releases](../../releases.md) and [decision D03](../../decisions.md).
