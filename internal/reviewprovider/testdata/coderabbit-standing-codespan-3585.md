<!-- coderabbit-ai-generated:v1 -->

<!-- This is an auto-generated comment: summarize by coderabbit.ai -->
<!-- review_stack_entry_start -->

<a href="https://app.coderabbit.ai/change-stack/benhook1013/FireMUD/pull/3585?scope=ghh_OusAJGA4HG8ljoOV0wJvVx8NmnZIjc2DdjmxOu0xZWA&amp;cs_source=review_comment"><picture><source media="(prefers-color-scheme: dark)" srcset="https://storage.googleapis.com/coderabbit_public_assets/review-stack-buttons-v1/explain-change-dark.svg"><source media="(prefers-color-scheme: light)" srcset="https://storage.googleapis.com/coderabbit_public_assets/review-stack-buttons-v1/explain-change.svg"><img src="https://storage.googleapis.com/coderabbit_public_assets/review-stack-buttons-v1/explain-change.svg" alt="Explain Change →" height="32"></picture></a>

<!-- review_stack_entry_end -->
<!-- recent_review_status_start -->

No actionable comments were generated in the recent review.

<!-- recent_review_status_end -->
<a href="https://app.coderabbit.ai/change-stack/benhook1013/FireMUD/pull/3585/commits/3c9461e72217880431c1c29bff8acb5f49d060a2/runs/ba2a803e-918b-4624-bae5-f619b1576ca0/overview?scope=ghh_OusAJGA4HG8ljoOV0wJvVx8NmnZIjc2DdjmxOu0xZWA&amp;cs_focus=merge-risk"><picture><source media="(prefers-color-scheme: dark)" srcset="https://storage.googleapis.com/coderabbit_public_assets/review-finding-badges-v1/score-link-v1/3-dark.svg"><img src="https://storage.googleapis.com/coderabbit_public_assets/review-finding-badges-v1/score-link-v1/3.svg" width="300" alt="Review score 3/5 · Moderate merge risk · Why this score? Open details in Change Stack"></picture></a>

<!-- final_review_risk_start -->
<!-- final_review_risk_label
**Merge Risk:** **🟡 Moderate** · up to `3c946`
-->
<!-- final_review_risk_coverage:{"sourceCommitId":"3c9461e72217880431c1c29bff8acb5f49d060a2","coveredCommitId":"3c9461e72217880431c1c29bff8acb5f49d060a2","kind":"reviewed"} -->

Stacked PRs will validate fewer modules, so changes to shared code can break dependents without those checks catching it until the PR targets develop. Full-scope checks remain for develop and main, but the executable CI change warrants moderate merge risk under the delivery-exposure policy.

<!-- final_review_risk_target https://app.coderabbit.ai/change-stack/benhook1013/FireMUD/pull/3585/commits/3c9461e72217880431c1c29bff8acb5f49d060a2/runs/ba2a803e-918b-4624-bae5-f619b1576ca0/overview?scope=ghh_OusAJGA4HG8ljoOV0wJvVx8NmnZIjc2DdjmxOu0xZWA&cs_focus=merge-risk -->
<!-- final_review_risk_end -->
<details>
<summary><strong>Architecture risk:</strong> <strong><picture><img src="https://storage.googleapis.com/coderabbit_public_assets/review-comment-icons-v1/risk-low-16.svg" width="16" height="16" align="absmiddle" alt=""></picture> Low</strong> · up to <code>3c946</code></summary>
<dl>
<dd>
<br>

<!-- architecture_review_start -->
<!-- architecture_review_label
### Architecture Summary

**Architecture risk:** **🔵 Low** · up to `3c946`
-->

For PRs targeting neither main nor develop, CI now passes stacked mode so the classifier can narrow eligible shared-path validation to directly affected modules when forceAll is false.

For PRs targeting neither main nor develop, CI supplies stacked=true, allowing the classifier to select directly affected modules for eligible shared paths when forceAll is false, while other full-scope cases remain.

**Changed areas:** `design`

<details>
<summary><strong>Review details</strong></summary>
<dl>
<dd>
<br>

**Systems and components**
- _observed_ — 1 changed file mapped to design.

</dd>
</dl>
</details>
<!-- architecture_review_end -->

</dd>
</dl>
</details>
<!-- walkthrough_start -->

<details>
<summary><strong>Summary</strong></summary>
<dl>
<dd>
<br>

<!-- This is an auto-generated comment: release notes by coderabbit.ai -->

**CI scope for stacked PRs** (`.github/scripts/classify-change-scope.cjs`, `.github/workflows/ci.yml`)

- `classifyChangeScope` accepts `options.stacked`. It is active only when `forceAll` is false.
- In stacked mode:
  - `.github/workflows/`, `.github/actions/`, and `.github/scripts/` select no module.
  - `protos/<service>/` selects that service. `protos/spring-cloud-gateway/` selects `spring-cloud-gateway`.
  - `services/common-*` selects that module.
  - Other shared-prefix paths keep their full-scope behavior.
- `ci.yml` passes `stacked: true` when the PR base is not `main` or `develop`. Otherwise it passes `false`.
- Non-stacked behavior is unchanged.

**Docs** (`design/architecture/system-architecture-cicd.md`): updated module-selection rules for shared and toolchain inputs.

**Tests** (`classify-change-scope.test.cjs`): adds stacked-mode cases, including the `forceAll` override.

**Validation gaps**
- The author reports `node --test` (35 passing) and `dev-tools/tests/ci-lightweight-scope-contract.sh` passed. I did not run them.
- No live stacked PR was tested.
- Stacked PRs check fewer dependents. Breakage of a dependent of a common module may reach `develop` before CI catches it.
- The classifier runs from the base checkout, so stacked branches get this logic only after merge into `develop`.

<!-- end of auto-generated comment: release notes by coderabbit.ai -->
Stacked pull requests now check directly changed modules for selected shared paths. Pull requests targeting `main` or `develop` retain full-scope checks. The CI workflow passes the stacked-mode flag to the classifier based on the PR base branch.

**Changes: Stacked PR module scope**

|Layer / File(s)|Summary|
|:---|:---|
|**Classify stacked changes** <br> `.github/scripts/classify-change-scope.cjs`, `.github/scripts/classify-change-scope.test.cjs`|In stacked mode, selected shared Java and protocol paths map to directly affected modules, while workflow, action, and script paths select none. Toolchain and other specified shared inputs still select all modules. Tests cover these rules and the `forceAll` override.|
|**Pass stacked mode to CI** <br> `.github/workflows/ci.yml`, `design/architecture/system-architecture-cicd.md`|The workflow sets stacked mode when the PR base is neither `main` nor `develop`. The architecture document describes the corresponding scope rules.|

<!-- change_assessment_start -->
**Estimated code review effort:** 2 (Simple) | ~12 minutes

<!-- change_assessment_commit:"3c9461e72217880431c1c29bff8acb5f49d060a2" -->
<!-- change_assessment_priority:{"version":1,"urgency":"p2","manual":false} -->
**Change:** Other
<!-- change_assessment_end -->

**Suggested reviewers:** `codex`

</dd>
</dl>
</details>

<!-- walkthrough_end -->
<!-- pre_merge_checks_walkthrough_start -->

<details>
<summary><strong>Pre-merge checks: <sup><picture><img src="https://storage.googleapis.com/coderabbit_public_assets/pre-merge-checks-counter-passed-14-v2.svg" width="14" height="14" align="middle" alt="Passed" title="Passed"></picture></sup> 4</strong></summary>
<dl>
<dd>
<br>

| Check | Explanation |
| :- | :- |
| ![Passed](https://storage.googleapis.com/coderabbit_public_assets/pre-merge-checks-passed.svg)&nbsp;Title check | The title "ci: check only directly changed modules on stacked PRs" names the main change: on stacked PRs, CI classifies only the modules directly changed. The raw summary and objectives confirm the cl… |
| ![Passed](https://storage.googleapis.com/coderabbit_public_assets/pre-merge-checks-passed.svg)&nbsp;Description check | The description follows the template's main sections: Summary, What Changed, Validation, and Notes. The Summary states the purpose and the CI-time outcome for stacked PRs. What Changed lists the class… |
| ![Passed](https://storage.googleapis.com/coderabbit_public_assets/pre-merge-checks-passed.svg)&nbsp;Linked Issues check | Check skipped because no linked issues were found for this pull request. |
| ![Passed](https://storage.googleapis.com/coderabbit_public_assets/pre-merge-checks-passed.svg)&nbsp;Out of Scope Changes check | Check skipped because no linked issues were found for this pull request. |

<details>
<summary><strong>Full details: Title check</strong></summary>
<dl>
<dd>
<br>

**Explanation**

The title "ci: check only directly changed modules on stacked PRs" names the main change: on stacked PRs, CI classifies only the modules directly changed. The raw summary and objectives confirm the classifier's stacked option and the ci.yml wiring. The title is specific and concise, and it follows a conventional commit style.

</dd>
</dl>
</details>

<details>
<summary><strong>Full details: Description check</strong></summary>
<dl>
<dd>
<br>

**Explanation**

The description follows the template's main sections: Summary, What Changed, Validation, and Notes. The Summary states the purpose and the CI-time outcome for stacked PRs. What Changed lists the classifier, ci.yml, and doc updates. Validation lists the commands run and states that a live stacked PR was not tested. The LOC Impact section is generated by a workflow, so its absence from the author text is acceptable. The description does not link a related issue or design doc, which the Summary section asks for, but this is a non-critical gap.

</dd>
</dl>
</details>

</dd>
</dl>
</details>

<!-- pre_merge_checks_walkthrough_end -->
<!-- finishing_touch_checkbox_start -->

<details>
<summary><strong>Finishing Touches</strong></summary>
<dl>
<dd>
<br>

<details open>
<summary><strong>Generate unit tests</strong></summary>
<dl>
<dd>
<br>

- [ ] <!-- {"checkboxId": "6ba7b810-9dad-11d1-80b4-00c04fd430c8", "radioGroupId": "utg-output-choice-group-7867509060"} --> Commit to this branch
- [ ] <!-- {"checkboxId": "f47ac10b-58cc-4372-a567-0e02b2c3d479", "radioGroupId": "utg-output-choice-group-7867509060"} --> Create a new PR

</dd>
</dl>
</details>

</dd>
</dl>
</details>

<!-- finishing_touch_checkbox_end -->

<!-- autopilot:start -->
- [ ] <!-- {"checkboxId":"2708ad07-9f24-4260-9c11-7dc76a49f2e3"} --> <strong title="Keep fixing CodeRabbit findings and required CI, and resolving merge conflicts">Autofix</strong> · Keep fixing CodeRabbit findings and required CI, and resolving merge conflicts
<!-- autopilot:end -->
<!-- tips_start -->



Thanks for using [CodeRabbit](https://coderabbit.ai?utm_source=oss&utm_medium=github&utm_campaign=benhook1013/FireMUD&utm_content=3585)! It's free for OSS, and your support helps us grow. If you like it, consider giving us a shout-out.

<details>
<summary><strong>Share</strong></summary>
<dl>
<dd>
<br>

- [X](https://twitter.com/intent/tweet?text=I%20just%20used%20%40coderabbitai%20for%20my%20code%20review%2C%20and%20it%27s%20fantastic%21%20It%27s%20free%20for%20OSS%20and%20offers%20a%20free%20trial%20for%20the%20proprietary%20code.%20Check%20it%20out%3A&url=https%3A//coderabbit.ai)
- [Mastodon](https://mastodon.social/share?text=I%20just%20used%20%40coderabbitai%20for%20my%20code%20review%2C%20and%20it%27s%20fantastic%21%20It%27s%20free%20for%20OSS%20and%20offers%20a%20free%20trial%20for%20the%20proprietary%20code.%20Check%20it%20out%3A%20https%3A%2F%2Fcoderabbit.ai)
- [Reddit](https://www.reddit.com/submit?title=Great%20tool%20for%20code%20review%20-%20CodeRabbit&text=I%20just%20used%20CodeRabbit%20for%20my%20code%20review%2C%20and%20it%27s%20fantastic%21%20It%27s%20free%20for%20OSS%20and%20offers%20a%20free%20trial%20for%20proprietary%20code.%20Check%20it%20out%3A%20https%3A//coderabbit.ai)
- [LinkedIn](https://www.linkedin.com/sharing/share-offsite/?url=https%3A%2F%2Fcoderabbit.ai&mini=true&title=Great%20tool%20for%20code%20review%20-%20CodeRabbit&summary=I%20just%20used%20CodeRabbit%20for%20my%20code%20review%2C%20and%20it%27s%20fantastic%21%20It%27s%20free%20for%20OSS%20and%20offers%20a%20free%20trial%20for%20proprietary%20code)

</dd>
</dl>
</details>

<!-- tips_end -->

<!-- verify_invitation_start -->
### CodeRabbit Verify

<!-- verify-organization-approval -->
<!-- verify-funding-notice:start -->
Verify needs a billing update. Ask a billing admin to review Agent access. [Open billing](<https://app.coderabbit.ai/settings/billing?orgId=3bb809eb-df1e-4a37-989b-1247045a9ca5&orgProvider=github>)
<!-- verify-funding-notice:end -->
<!-- verify_invitation_end -->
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
- **Repository**: [benhook1013/FireMUD](<https://github.com/benhook1013/FireMUD>)
- **Branch**: [ci/light-stacked-module-scope](<https://github.com/benhook1013/FireMUD/tree/ci%2Flight-stacked-module-scope>)
- **File**: [.coderabbit.yaml](<https://github.com/benhook1013/FireMUD/blob/3c9461e72217880431c1c29bff8acb5f49d060a2/.coderabbit.yaml>)
- **Commit**: [3c9461e](<https://github.com/benhook1013/FireMUD/commit/3c9461e72217880431c1c29bff8acb5f49d060a2>)
- **Layers**: Repository YAML (base), Organization UI (inherited)
- **Review profile**: ASSERTIVE
- **Plan**: Advanced
- **Run ID**: `ba2a803e-918b-4624-bae5-f619b1576ca0`

</dd>
</dl>
</details>

<details>
<summary><strong><picture><source media="(prefers-color-scheme: dark)" srcset="https://storage.googleapis.com/coderabbit_public_assets/review-comment-icons-v1/git-commit-horizontal-dark.svg"><img src="https://storage.googleapis.com/coderabbit_public_assets/review-comment-icons-v1/git-commit-horizontal.svg" width="16" height="16" align="absmiddle" alt=""></picture> Commits</strong></summary>
<dl>
<dd>
<br>

Reviewing files that changed from the base of the PR and between e68ee31fa70a4cdde7c6c5be65856b9d035e947a and 3c9461e72217880431c1c29bff8acb5f49d060a2.

</dd>
</dl>
</details>

<details>
<summary><strong><picture><source media="(prefers-color-scheme: dark)" srcset="https://storage.googleapis.com/coderabbit_public_assets/review-comment-icons-v1/file-plus-corner-dark.svg"><img src="https://storage.googleapis.com/coderabbit_public_assets/review-comment-icons-v1/file-plus-corner.svg" width="16" height="16" align="absmiddle" alt=""></picture> Files selected for processing: 4</strong></summary>
<dl>
<dd>
<br>

* `.github/scripts/classify-change-scope.cjs`
* `.github/scripts/classify-change-scope.test.cjs`
* `.github/workflows/ci.yml`
* `design/architecture/system-architecture-cicd.md`

</dd>
</dl>
</details>

**Included review availability:** This review used your included allowance. Your plan provides up to 1 included review per hour; 0 remain after this review.

</dd>
</dl>
</details>
</h6>

<!-- recent_review_end -->
