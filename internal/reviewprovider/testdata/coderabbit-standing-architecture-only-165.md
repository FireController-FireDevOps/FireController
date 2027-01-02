<!-- coderabbit-ai-generated:v1 -->

<!-- This is an auto-generated comment: summarize by coderabbit.ai -->
<!-- review_stack_entry_start -->

<a href="https://app.coderabbit.ai/change-stack/FireController-FireDevOps/FireController/pull/165?scope=ghh_OusAJGA4HG8ljoOV0wJvVx8NmnZIjc2DdjmxOu0xZWA&amp;cs_source=review_comment"><picture><source media="(prefers-color-scheme: dark)" srcset="https://storage.googleapis.com/coderabbit_public_assets/review-stack-buttons-v1/explain-change-dark.svg"><source media="(prefers-color-scheme: light)" srcset="https://storage.googleapis.com/coderabbit_public_assets/review-stack-buttons-v1/explain-change.svg"><img src="https://storage.googleapis.com/coderabbit_public_assets/review-stack-buttons-v1/explain-change.svg" alt="Explain Change →" height="32"></picture></a>

<!-- review_stack_entry_end -->
<!-- walkthrough_start -->

<details>
<summary><strong>Summary</strong></summary>
<dl>
<dd>
<br>

<!-- This is an auto-generated comment: release notes by coderabbit.ai -->

Test-only change: 35 files in `internal/backup` (+313/-411). No production code changes. Tests reuse seeded fixtures and bundle copies instead of rebuilding them per case. Some mutation cases are removed, and two tests are deleted: `TestPresentationBundlePreservesNameAndFullHistory` and `TestTrackingBundleRestoresRecordsAndHistory`. Those corruption paths lose regression coverage.

Author-reported, not verified here: `go vet ./...` passes. Map-import race time drops from 118.9 s to 62.7 s. Linux `make smoke` runtime drops from 73.6 s to 27.3 s. Full-race failures also reproduce at `#144`'s head. They are attributed to `#144` and not fixed here.

<!-- end of auto-generated comment: release notes by coderabbit.ai -->
The diff changes backup tests only. Many corruption tests now reuse fixtures and copied bundles, while selected mutation and cancellation cases are removed or narrowed. Restore tests seed additional records and verify restored and source rows. Fixture setup and refusal assertions are also shared.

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

The backup tests exercise fewer corruption and cancellation cases and add checks that restore leaves source tables unchanged. That changes what the suite verifies, not how backup or restore works in production.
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
|         Title check        | ![Passed](https://storage.googleapis.com/coderabbit_public_assets/pre-merge-checks-passed.svg) | The title "Re-slice 10a: CI batch 1 for backup tests" names the main change: it ports CI batch 1's backup-test changes onto the stack's versions. The diff, which trims and shares test fixtures across … |
|      Description check     | ![Passed](https://storage.googleapis.com/coderabbit_public_assets/pre-merge-checks-passed.svg) | The description covers the main sections of the template. The "What and why" section explains the purpose: it re-slices CI batch 1 backup test changes, keeps `#144`'s backup floor, and is test-side only… |
|     Linked Issues check    | ![Passed](https://storage.googleapis.com/coderabbit_public_assets/pre-merge-checks-passed.svg) | Check skipped because no linked issues were found for this pull request.                                                                                                                                  |
| Out of Scope Changes check | ![Passed](https://storage.googleapis.com/coderabbit_public_assets/pre-merge-checks-passed.svg) | Check skipped because no linked issues were found for this pull request.                                                                                                                                  |

<details>
<summary><strong>Full details: Title check</strong></summary>
<dl>
<dd>
<br>

**Explanation**

The title "Re-slice 10a: CI batch 1 for backup tests" names the main change: it ports CI batch 1's backup-test changes onto the stack's versions. The diff, which trims and shares test fixtures across internal/backup test files, matches that scope. The title uses internal stack jargon ("Re-slice 10a"), but it still identifies the primary change.

</dd>
</dl>
</details>

<details>
<summary><strong>Full details: Description check</strong></summary>
<dl>
<dd>
<br>

**Explanation**

The description covers the main sections of the template. The "What and why" section explains the purpose: it re-slices CI batch 1 backup test changes, keeps `#144`'s backup floor, and is test-side only. The "How it was checked" section lists the checks run, including go vet, race tests, and smoke commands. The template comment asks for checks and, for visual changes, screenshots. This PR has no visual changes, so omitting screenshots is acceptable.

</dd>
</dl>
</details>

</dd>
</dl>
</details>

<!-- pre_merge_checks_walkthrough_end -->
<!-- autopilot:start -->
- [ ] <!-- {"checkboxId":"2708ad07-9f24-4260-9c11-7dc76a49f2e3"} --> <strong title="Keep fixing CodeRabbit findings and required CI, and resolving merge conflicts">Autofix</strong> · Keep fixing CodeRabbit findings and required CI, and resolving merge conflicts
<!-- autopilot:end -->
<!-- post_merge_actions_start -->



<!-- post_merge_actions_end -->
<!-- recent_review_start -->

<h6>
<details>
<summary><strong><picture><img src="https://storage.googleapis.com/coderabbit_public_assets/review-comment-icons-v1/info.svg" width="12" height="12" align="absmiddle" alt=""></picture> Recent review info</strong></summary>
<dl>
<dd>
<br>

<!-- review_info_content -->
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

<details>
<summary><strong><picture><source media="(prefers-color-scheme: dark)" srcset="https://storage.googleapis.com/coderabbit_public_assets/review-comment-icons-v1/file-no-changes-dark.svg"><img src="https://storage.googleapis.com/coderabbit_public_assets/review-comment-icons-v1/file-no-changes.svg" width="16" height="16" align="absmiddle" alt=""></picture> Files with no reviewable changes: 6</strong></summary>
<dl>
<dd>
<br>

* internal/backup/explicit_order_test.go
* internal/backup/external_hosted_test.go
* internal/backup/managed_status_schema_test.go
* internal/backup/project_management_compatibility_test.go
* internal/backup/review_rounds_test.go
* internal/backup/worker_retirement_test.go

</dd>
</dl>
</details>

</dd>
</dl>
</details>
</h6>

<!-- recent_review_end -->
