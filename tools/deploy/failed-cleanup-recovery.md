# Bounded failed-rehearsal lifecycle: adoption and recovery

## Candidate boundaries

The helper candidate remains unactivated. Earlier source-compatibility checks are historical evidence, not proof of the currently serving generation. Each adoption must qualify the exact selected source, packaged helper dependency closure and immutable manifest against the current operation preimage. These helper changes require no database schema, backup cap or backup format change. Existing default behavior is unchanged.

For a future bounded rehearsal, the explicit configuration `failed_equivalent_cleanup: true` enables both retained supervisor observation and equivalent-copy disposal. The preparer refuses missing or changed runtime helpers against the selected package manifest. The runtime closure is `artifact_retention.py`, `rehearsal_operation.py`, `owned_group.py`, `bounded_rehearsal.py`, `failed_equivalent.py`, `supervised_failure.py`, `supervised_equivalent.py`, `rehearsal_storage.py`, `rehearsal_storage_contract.py` and `rehearsal_launch_contract.py`; all must be listed by hash even when cleanup is disabled; the package also needs the updated preparer and its existing successor/template dependencies. Never install only one changed Python file into the active package. Use a new immutable versioned helper directory, verify every manifest hash, preserve the current package as rollback, and render a fresh operation with the existing approved deployment supervisor. Do not repoint active or pending operations.

Every generated bounded supervised rehearsal requires `systemd-run` from systemd 255 or later, whether or not `failed_equivalent_cleanup` is enabled. Check the version before staging. Verify the launcher's unit and invocation ID receipt separately during the disposable rehearsal below. Equivalent-copy disposal remains opt-in.

The option does not make a failed rehearsal pass. A completed disposition retains its original failure, canonical source, original runner, start/supervisor/failure proof, durable disposition intent and receipt. Only the two freshly created, byte-identical database and runner copies can be removed. Unknown service outcomes, changed custody, unique output, sidecars or unexpected sandbox artifacts are retained. Historical failed operations are never enrolled.

Foreground explicit absent-output repair uses the same workspace lock and all three original lease identities recorded in a version-2 intent. An exact existing final receipt is checked and synchronized without replacement; a conflicting receipt is refused. Interrupted version-1 intents do not bind the original budget and source leases and remain fenced. Already completed, valid version-1 receipts remain readable during ordinary admission.

## Durable intent and receipt checkpoints

These are the current owner outcomes, not permission to widen recovery. A durable start or intent must precede side effects. File sync preserves record contents, but a published or removed directory entry is not durable until its parent is synced. Link, rename, and pathname visibility do not replace that sync. Absence after interruption does not identify the remover or prove their authority.

| Last reliable checkpoint | Authorized outcome after interruption |
| --- | --- |
| Before durable disposition intent | No disposition replay or inference. Preserve the original evidence; admission refuses unresolved work. |
| Foreground v2 intent synced, exact output already absent | Explicit original-owner repair rechecks all three leases, proof, source, and empty data. It can sync the data directory and publish or resync the receipt without removing anything. |
| Supervised v2 intent synced, both copies still present | Leave fenced; the supported continuation does not retry database removal. |
| Supervised v2 intent synced, database absent and exact staged runner retained | Explicit original-owner settlement rechecks custody, syncs the data directory, removes the exact retained runner, and syncs its parent before publishing a receipt. |
| Supervised v2 intent synced, both copies absent, no valid receipt | Leave fenced. The v2 intent does not record independent durable authorization for the final removal, and absence cannot establish it. |
| Exact terminal receipt with matching intent and proof | Use the owning validator. Foreground repair can resync the exact receipt; supervised continuation refuses an existing receipt. |
| Mismatched custody, conflicting receipt, or interrupted v1 intent | Leave fenced; never replace evidence or retry the original action. |

The failing foreground case in `test_crash_injection.py` stops a disposable test child after each completed `fsync`, `link`, `rename`, `replace`, `unlink` and `rmdir` it reaches. It covers intent publication and sync, temporary-database unlink, and the disposal receipt's staged-file sync, publication link and parent-directory sync. It does not stop between individual JSON writes. The uninterrupted run checks that the intent file sync, publication and parent sync precede database unlink. Recovery after process exit and syscall order do not prove power-loss persistence. The supervised equivalent-copy checkpoints in the table still need direct interruption qualification: both copies present, only the exact runner retained, both copies absent without a receipt, and interruptions around receipt publication. The hosted scoped-failure handoff and observed-success recovery checks do not cover those disposition checkpoints.

The [hosted rehearsal storage proof](../../.github/workflows/rehearsal-storage-proof.yml) gives the volume-backend job one eight-minute budget, including checkout, builds and all proof phases. The phase-level timeouts do not reserve time for the final observed-v2 success step. Treat a canceled, skipped or unstarted step as missing evidence for that exact revision, even if an earlier phase passed.

The backend TEMP trace uses the standalone Python fixture with its own temporary directory. It does not prove where the packaged runner placed SQLite TEMP spill files in either launch mode. Keep that distinction when recording qualification: WAL growth and a passing packaged launch are not a TEMP-path witness.

Foreground v2 absent-output repair is currently an original Python owner operation, not a supported `bounded_rehearsal.py --settle-*` command. The entrypoint is `failed_equivalent_repair.settle_absent`. Use the repair module from the same reviewed revision and verify it against that revision; if it is not in the immutable runtime package, provision it separately without replacing runtime package files. The original owner must supply the original operation and all three custody leases. Do not substitute another settlement mode. The repair never removes output that remains present.

Ordinary admission is not explicit settlement. Successful duplicate disposition has its own intent and validator, not fallback authority for failed or supervised operations.

Prepared-image admission likewise has a separate no-replay fence and publishes its completion witness only after syncing the prepared receipt. If completion publication and its rollback both fail, presence alone cannot establish completion. Preserve the original preparation custody and do not apply the rehearsal recovery paths to that case.

Interrupted-operation descriptor custody and verified executable retention remain with the disposition owner. The independent preparation sync boundary and durable final runner-removal authority remain separate follow-ups.

## Interrupted successful duplicate disposition

A new bounded rehearsal never finishes a previous operation's interrupted cleanup. A valid successful-disposition receipt must have its original intent and matching retained proof. A receipt without its intent, or a pending intent without its receipt, blocks ordinary admission. Inspect the original workspace before recovery.

To finish only the original, verified duplicate removal, invoke `bounded_rehearsal.py --settle-success --operation ORIGINAL` with that operation's original `--root`, `--budget-lease`, `--source-lease`, and `--lease` paths (and applicable original UID options). Do not pass new runner or source inputs. Recovery uses the retained intent and rechecks the lease identities, original source, retained proof, and any remaining duplicate identities. It also rechecks the original runner when the intent records a staged runner copy. A foreground intent has no staged runner identity, so settlement does not recheck its original runner. Recovery does not run a rehearsal, adopt a different workspace, or authorize disposal of unique artifacts.

If both a successful-disposition intent and `report-handoff-intent.json` remain, use the original custody and the supported `--settle-scoped-report` path first. It verifies the already-prepared disposition without a preparation flag. Continue with `--settle-success` only after the report handoff retires. If the required original supervisor witness is missing, leave the operation fenced; do not substitute the duplicate-settlement path.

Bounded admission and explicit recovery both take the workspace directory lock before their receipt checks and hold it until they finish; the three separate leases still govern their original custody domains.

## Interrupted operation

An intent without the final `supervised-equivalent-disposal.json` receipt remains blocked. This is intentional: do not delete the intent, bypass admission, rerun the old operation or recursively remove its directory. Reacquire the exact operation's budget, immutable-source and consumer leases before investigation. Verify all protected source hashes and current service invocation/cgroup identity; a missing unit or idle lease alone is not termination proof.

Inspect the two named duplicate paths against the durable intent:

- Both present: no retry of deletion is authorized by this protocol; retain the operation for explicit disposition after fresh equivalence checks.
- Database absent, runner present: this is the observed inventory; it does not prove who removed the database copy or whether an unlink completed durably. Runner disposition is incomplete. For a version-2 prepared intent, use the explicit supervised settlement for the same original operation with its original root and all three original leases. The owner rechecks the recorded terminal invocation, remaining runner and protected inputs before recording completion. Version-1 interrupted intents do not bind all original leases and remain fenced; preserve the runner and inputs. Do not supply new source/runner paths or infer disposal authority from absence.
- Both absent, receipt missing: an unlink or synchronization may have finished, but completion was not recorded. Preserve all evidence; there is no automatic supervised settlement adapter yet. Do not synthesize a receipt from absence alone.
- Complete, valid receipt: the bounded producer accepts the retained small proof/scaffolding as a resolved slot. This does not authorize removing the canonical source, application rollback image or any other operation.

Do not reset a failed systemd unit merely to make a dashboard green. Terminal-unit retirement must be limited to the same captured invocation after fresh verification under the owning operation's custody; changed or uncertain units remain unresolved. Existing systemd observation is not a general service-cleanup tool.

The two targeted child-process cases in `test_failed_equivalent_repair.py` stop after complete intent publication or after the temporary database unlink, before the disposal receipt. The broader foreground matrix above covers the receipt publication and sync checkpoints. The supervised handoff tests model dispatch; they are not proof of real systemd execution, RootDirectory mounts, service cgroup termination or complete platform cleanup. The separate [hosted qualification workflow](../../.github/workflows/rehearsal-storage-proof.yml) mounts disposable ext4 on a Linux runner and exercises real supervised fixture launches, including scoped failure and observed-success report recovery. It does not qualify the production runner or storage; qualify those separately before use.

Run the checked-in helper tests from the repository root with Python 3.11 or later. This is the local test-suite minimum, not a substitute for qualifying the deployed host and its interpreter with the exact package:

    (umask 022; python3 -m unittest discover -s tools/deploy -p 'test_*.py')

Before production adoption, qualify the exact immutable package with a guarded disposable supervised rehearsal against synthetic data and obtain explicit approval for the default-off option. Do not use a production runner or live database for local tests.

A scoped run that leaves `scoped-failure-intent.json` retained the exact owner-observed failure before cleanup. The intent is not a terminal receipt and does not authorize disposal or another run of the original consumer.

If a bounded launch recorded versioned recovery custody, use `bounded_rehearsal.py --settle-scoped-failure --operation ORIGINAL` with the original root, three lease paths, exact storage policy and applicable UID options. This removes only the named empty output directory and verified launcher, then records the original failure. For observed supervised failures, the same failed invocation must still be inspectable and its cgroup empty. If the unit was collected, replaced or reset, leave the workspace intact for operator inspection. Recovery never deletes the database copy, retires a unit or enrolls artifacts. This command is separate from equivalent-copy disposal.

For the supported interrupted v2 supervised equivalent-copy disposition, use `bounded_rehearsal.py --settle-supervised --operation ORIGINAL` with the original root, all three leases, and applicable UID options. Do not pass launch inputs or a storage policy. This continuation requires the exact original failure proof, the database copy absent at the checked path, and the original staged runner still present. This is not a generic historical recovery command. It refuses v1 intents, changed receipts, missing evidence, and other cleanup phases, including when both the database copy and staged runner are already absent. It does not rerun the rehearsal or turn the original failure into success.

When settling a scoped **successful** report, add `--prepare-equivalent-disposition` only while the original report handoff is still present, to prepare later disposal of an independently verified byte-equivalent copy. It writes the disposition intent without deleting the copy. Then use `--settle-success` separately with the original leases. A non-equivalent output or missing original report handoff may not be promoted into a deletion intent.

The settlement CLI uses its default 1 GiB database verification cap. Older recovery records do not establish a larger launch cap. If an external Python owner configured a larger cap, only that owner's original invocation record can supply it to the matching Python recovery handler, within the launch contract (maximum 8 GiB). Do not infer it from the retained file size or change the storage policy to get past a refusal. If the original cap is unavailable, preserve the workspace.

Successful supervised disposition still requires its expected owned scaffold inventory. An unexpected root-owned scaffold is not permission to remove it. Preserve the workspace and refer it to the original systemd owner for verified retirement; do not apply the failure-only scaffold path to a successful disposition.
