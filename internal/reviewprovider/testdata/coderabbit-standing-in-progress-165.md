<!-- coderabbit-ai-generated:v1 -->

<!-- This is an auto-generated comment: summarize by coderabbit.ai -->
<!-- review_stack_entry_start -->

<a href="https://app.coderabbit.ai/change-stack/FireController-FireDevOps/FireController/pull/165?cs_source=review_comment"><picture><source media="(prefers-color-scheme: dark)" srcset="https://storage.googleapis.com/coderabbit_public_assets/review-stack-buttons-v1/explain-change-dark.svg"><source media="(prefers-color-scheme: light)" srcset="https://storage.googleapis.com/coderabbit_public_assets/review-stack-buttons-v1/explain-change.svg"><img src="https://storage.googleapis.com/coderabbit_public_assets/review-stack-buttons-v1/explain-change.svg" alt="Explain Change →" height="32"></picture></a>

<!-- review_stack_entry_end -->
<!-- This is an auto-generated comment: review in progress by coderabbit.ai -->

> [!NOTE]
> <picture><source media="(prefers-color-scheme: dark)" srcset="https://storage.googleapis.com/coderabbit_public_assets/review-in-progress-v2/loading-dark.gif"><source media="(prefers-color-scheme: light)" srcset="https://storage.googleapis.com/coderabbit_public_assets/review-in-progress-v2/loading-light.gif"><img width="491" alt="CodeRabbit ASCII loading animation" src="https://storage.googleapis.com/coderabbit_public_assets/review-in-progress-v2/loading-light.gif"></picture>
> 
> Currently processing new changes in this PR. This may take a few minutes, please wait...

<details>
<summary><strong><picture><img src="https://storage.googleapis.com/coderabbit_public_assets/review-comment-icons-v1/info.svg" width="16" height="16" align="absmiddle" alt=""></picture> Review info</strong></summary>
<dl>
<dd>
<br>

<details>
<summary><strong><picture><source media="(prefers-color-scheme: dark)" srcset="https://storage.googleapis.com/coderabbit_public_assets/review-comment-icons-v1/cog-dark.svg"><img src="https://storage.googleapis.com/coderabbit_public_assets/review-comment-icons-v1/cog.svg" width="16" height="16" align="absmiddle" alt=""></picture> Run configuration</strong></summary>
<dl>
<dd>
<br>

- **Source mode**: Auto
- **Repository**: [FireController-FireDevOps/FireController](<https://github.com/FireController-FireDevOps/FireController>)
- **Branch**: [reslice-10a-ci-batch1-backup](<https://github.com/FireController-FireDevOps/FireController/tree/reslice-10a-ci-batch1-backup>)
- **File**: [.coderabbit.yaml](<https://github.com/FireController-FireDevOps/FireController/blob/073c99a85c7d68e6bc2c50394f5b29088e588127/.coderabbit.yaml>)
- **Commit**: [073c99a](<https://github.com/FireController-FireDevOps/FireController/commit/073c99a85c7d68e6bc2c50394f5b29088e588127>)
- **Layers**: Repository YAML
- **Review profile**: ASSERTIVE
- **Plan**: Advanced
- **Run ID**: `2285959d-4a77-4023-88a9-16bff1c31bc5`

</dd>
</dl>
</details>

<details>
<summary><strong><picture><source media="(prefers-color-scheme: dark)" srcset="https://storage.googleapis.com/coderabbit_public_assets/review-comment-icons-v1/git-commit-horizontal-dark.svg"><img src="https://storage.googleapis.com/coderabbit_public_assets/review-comment-icons-v1/git-commit-horizontal.svg" width="16" height="16" align="absmiddle" alt=""></picture> Commits</strong></summary>
<dl>
<dd>
<br>

Reviewing files that changed from the base of the PR and between 9b4959fe559af0dc8d95143a83e382b1a25ed0af and 073c99a85c7d68e6bc2c50394f5b29088e588127.

</dd>
</dl>
</details>

<details>
<summary><strong><picture><source media="(prefers-color-scheme: dark)" srcset="https://storage.googleapis.com/coderabbit_public_assets/review-comment-icons-v1/file-plus-corner-dark.svg"><img src="https://storage.googleapis.com/coderabbit_public_assets/review-comment-icons-v1/file-plus-corner.svg" width="16" height="16" align="absmiddle" alt=""></picture> Files selected for processing: 35</strong></summary>
<dl>
<dd>
<br>

* `internal/backup/administration_cancel_test.go`
* `internal/backup/attempt_primary_key_inventory_test.go`
* `internal/backup/comparison_inventory_test.go`
* `internal/backup/coordination_import_test.go`
* `internal/backup/coordination_messages_test.go`
* `internal/backup/current_summary_inventory_test.go`
* `internal/backup/explicit_order_test.go`
* `internal/backup/external_hosted_test.go`
* `internal/backup/history_inventory_test.go`
* `internal/backup/history_scan_context_test.go`
* `internal/backup/inventory_test.go`
* `internal/backup/managed_retention_integrity_test.go`
* `internal/backup/managed_status_schema_test.go`
* `internal/backup/managed_worker_test.go`
* `internal/backup/map_import_test.go`
* `internal/backup/multiproject_connector_test.go`
* `internal/backup/operator_variables_test.go`
* `internal/backup/presentation_test.go`
* `internal/backup/project_management_compatibility_test.go`
* `internal/backup/project_map_test.go`
* `internal/backup/provider_resumption_test.go`
* `internal/backup/public_site_test.go`
* `internal/backup/public_window_inventory_test.go`
* `internal/backup/receipt_origin_test.go`
* `internal/backup/reservation_scope_inventory_test.go`
* `internal/backup/restore_test.go`
* `internal/backup/review_control_cancellation_test.go`
* `internal/backup/review_fronts_test.go`
* `internal/backup/review_rounds_test.go`
* `internal/backup/round_adoption_test.go`
* `internal/backup/route_policy_inventory_test.go`
* `internal/backup/shared_project_test.go`
* `internal/backup/tracking_test.go`
* `internal/backup/unified_job_progress_test.go`
* `internal/backup/worker_retirement_test.go`

</dd>
</dl>
</details>

</dd>
</dl>
</details>

<!-- end of auto-generated comment: review in progress by coderabbit.ai -->

<!-- walkthrough_start -->

<details>
<summary><strong>Summary</strong></summary>
<dl>
<dd>
<br>

<!-- This is an auto-generated comment: release notes by coderabbit.ai -->

This change updates test code only: 35 files in `internal/backup` (+313/-411). It does not change production behavior. Tests now share seeded fixtures and bundle copies instead of rebuilding them per case. Some mutation cases are removed, and two tests are deleted: `TestPresentationBundlePreservesNameAndFullHistory` and `TestTrackingBundleRestoresRecordsAndHistory`. Author-reported results: `go vet ./...` passes; map-import race time falls from 118.9 s to 62.7 s; `make smoke` runtime falls from 73.6 s to 27.3 s.

<!-- end of auto-generated comment: release notes by coderabbit.ai -->
The diff changes backup tests only. Many corruption tests reuse fixtures and copied bundles, while selected mutation and cancellation cases are removed or narrowed. Restore tests seed additional records and verify restored and source rows. Fixture setup and refusal assertions are also shared.

**Changes: Backup validation and restore tests**

|Layer / File(s)|Summary|
|:---|:---|
|**Reuse fixtures across backup validation tests** <br> `internal/backup/{comparison_inventory,coordination_import,coordination_messages,history_inventory,inventory,map_import,project_map,provider_resumption,public_site,public_window_inventory,receipt_origin,round_adoption,route_policy_inventory,shared_project,unified_job_progress,multiproject_connector}_test.go`|Tests prepare fixtures and bundles once, then use copies for individual corruption cases. Some schema-refusal checks use a shared assertion helper.|
|**Adjust corruption test cases** <br> `internal/backup/{attempt_primary_key_inventory,current_summary_inventory,explicit_order,external_hosted,managed_status_schema,managed_worker,project_management_compatibility,reservation_scope_inventory,review_fronts,review_rounds,worker_retirement}_test.go`|The tests retain selected corruption cases and remove others. The current-summary test adds reviewer and pull-number mutations.|
|**Narrow cancellation test phases** <br> `internal/backup/{administration_cancel,history_scan_context,review_control_cancellation}_test.go`|Cancellation tests select fewer phases. The history-scan fixture also changes when it triggers cancellation.|
|**Update restore and retention fixtures** <br> `internal/backup/{managed_retention_integrity,operator_variables,presentation,restore,tracking}_test.go`|Restore tests seed additional records and check source and restored rows. Fixture setup is extracted, and managed-retention cases use pristine tree copies.|

<!-- change_assessment_start -->


**Estimated code review effort:** 3 (Moderate) | ~25 minutes

<!-- change_assessment_commit:"073c99a85c7d68e6bc2c50394f5b29088e588127" -->
<!-- change_assessment_priority:{"version":1,"urgency":"p2","manual":false} -->
**Change:** Other · **Unblocks:** 4 PRs
<!-- change_assessment_end -->

**Suggested reviewers:** `codex`

</dd>
</dl>
</details>

<!-- walkthrough_end -->
<details>
<summary><strong>Security architecture risk:</strong> <strong><picture><img src="https://storage.googleapis.com/coderabbit_public_assets/review-comment-icons-v1/risk-unassessed-16.svg" width="16" height="16" align="absmiddle" alt=""></picture> Minimal</strong> · up to <code>073c9</code> · Partial coverage</summary>
<dl>
<dd>
<br>

<!-- architecture_review_start -->
<!-- architecture_review_label
### Security Architecture Review

**Security architecture risk:** **⚪ Minimal** · up to `073c9`
-->

<!-- architecture_review_partial_coverage -->

This rating uses incomplete evidence for blast radius and architecture impact. If a security risk limit applies, automatic approval requires a complete assessment.

Backup tests now reuse private fixture copies and check more seeded records after restore, while running fewer corruption and cancellation cases. This changes what CI verifies, not how backups run or what callers and operators must do.
<!-- architecture_review_end -->

</dd>
</dl>
</details>
<!-- pre_merge_checks_walkthrough_start -->

<details>
<summary><strong>Pre-merge checks: <sup><picture><img src="https://storage.googleapis.com/coderabbit_public_assets/pre-merge-checks-counter-passed-14-v2.svg" width="14" height="14" align="middle" alt="Passed" title="Passed"></picture></sup> 4</strong></summary>
<dl>
<dd>
<br>

|         Check name         |                                             Status                                             | Explanation                                                                                                                                                                                               |
| :------------------------ | :--------------------------------------------------------------------------------------------: | :-------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
|         Title check        | ![Passed](https://storage.googleapis.com/coderabbit_public_assets/pre-merge-checks-passed.svg) | The title "Re-slice 10a: CI batch 1 for backup tests" matches the main change: test-side edits in internal/backup that port CI batch 1 changes (shared fixtures, fewer repeated proofs, fewer test cases… |
|      Description check     | ![Passed](https://storage.googleapis.com/coderabbit_public_assets/pre-merge-checks-passed.svg) | The description has a 'What and why' section and a 'How it was checked' section, matching the repository template. The 'What and why' section explains the port of batch 1 changes, the scope (internal/… |
|     Linked Issues check    | ![Passed](https://storage.googleapis.com/coderabbit_public_assets/pre-merge-checks-passed.svg) | Check skipped because no linked issues were found for this pull request.                                                                                                                                  |
| Out of Scope Changes check | ![Passed](https://storage.googleapis.com/coderabbit_public_assets/pre-merge-checks-passed.svg) | Check skipped because no linked issues were found for this pull request.                                                                                                                                  |

<details>
<summary><strong>Full details: Title check</strong></summary>
<dl>
<dd>
<br>

**Explanation**

The title "Re-slice 10a: CI batch 1 for backup tests" matches the main change: test-side edits in internal/backup that port CI batch 1 changes (shared fixtures, fewer repeated proofs, fewer test cases) to the stack's versions of 35 files. It names the scope and the purpose, though it does not say what the batch does. It is specific enough for a reviewer scanning history.

</dd>
</dl>
</details>

<details>
<summary><strong>Full details: Description check</strong></summary>
<dl>
<dd>
<br>

**Explanation**

The description has a 'What and why' section and a 'How it was checked' section, matching the repository template. The 'What and why' section explains the port of batch 1 changes, the scope (internal/backup and docs, 35 files), and the test-only nature of the change. The 'How it was checked' section lists `go vet ./...`, race-test results, and smoke-test results. The template's HTML comment asks for the base branch to be noted; the description does not state a base branch explicitly, though it refers to the stack and develop/main ordering. The template also says the author should list checks run, which is done. The description also says the change covers docs, but the raw summary lists only internal/backup test files, so the docs scope is not reflected in the summary.

</dd>
</dl>
</details>

</dd>
</dl>
</details>

<!-- pre_merge_checks_walkthrough_end -->