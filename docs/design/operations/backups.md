# What can we restore?

## Invariants

- **TESTED** A backup preserves the database and the evidence its reviews depend on. [TestBundleCreateInspectFullStateReferencesAndForensicFiles](../../../internal/backup/bundle_test.go)
- **TESTED** Local retention verifies the newest keeper before pruning. [TestManagedRetentionVerifiesNewestKeeperBeforePruning](../../../internal/backup/managed_retention_test.go)
- **TESTED** A corrupt offsite download cannot earn a completion receipt or authorize pruning. [TestOffsiteCorruptDownloadCannotPublishOrPrune](../../../internal/offsite/transfer_test.go)
- **TESTED** Restoring creates an inactive installation with a new identity and revoked access. [TestRestoreInactiveRotatesIdentityRevokesAndPreservesRecords](../../../internal/backup/restore_test.go)

## Four different assurances

| Evidence | What it establishes |
| --- | --- |
| [Predeploy snapshot](deploys.md) | A recent database copy for migration rehearsal and rollback planning. Review capture files are outside it. |
| [Managed bundle](../../backups.md) | A consistent database, capture files and manifest with verified references and hashes. Jobs, messages, decisions and original evidence travel together. |
| [Offsite receipt](../../offsite-backups.md) | One destination has passed upload and download verification for this bundle. An archive appearing remotely is insufficient. |
| [Weekly restore proof](../../instance-health.md) | A selected remote copy can be fetched and restored inactive. Integrity, foreign keys and sample reads passed for that copy. Other destinations, client access and provider recovery still need separate proof. |

## Why freshness can differ

Local scheduling needs an explicit destination, interval and retention count. Even when the newest verified bundle alone exceeds the byte budget, retention protects it. After a schema change, a mismatch in the latest readable managed bundle makes the next backup due at startup. The offsite batch can report **unchanged** while waiting for a compatible source. Check the last verified success time at each destination. See [B28](../../behaviour-register.md#b28-schema-changes-make-a-fresh-managed-backup-due-at-startup) and [TestBatchSkipsStaleSchemaUntilFreshBackupArrives](../../../internal/offsite/batch_test.go).

An interrupted transfer resumes the pending publication before advancing. Local and remote retention each manage their own verified copies. Pruning locally never mirrors a deletion remotely. The offsite batch and restore proof wait for each other before allocating scratch space. [test_proof_waits_for_batch_before_allocating_scratch](../../../tools/restore-proof/test_restore_proof.py)

## After a loss

Use a reader matching the bundle's schema. Retain the producing release for older backups and keep remote credentials and encryption keys separately. Restore into an inactive location, establish fresh local access, then reconcile actions that may have happened after the snapshot. Provider work stays on hold through local activation. Restoring another backup starts that reconciliation again. See [decisions D16 and D19](../../decisions.md), [provider resumption](../../provider-resumption.md) and [TestProviderResumptionReleasedGenerationRestoresHeld](../../../internal/backup/provider_resumption_test.go).
