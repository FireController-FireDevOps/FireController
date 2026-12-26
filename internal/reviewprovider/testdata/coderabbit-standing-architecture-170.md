<!-- coderabbit-ai-generated:v1 -->

<!-- This is an auto-generated comment: summarize by coderabbit.ai -->
<!-- review_stack_entry_start -->

<a href="https://app.coderabbit.ai/change-stack/FireController-FireDevOps/FireController/pull/170?scope=ghh_OusAJGA4HG8ljoOV0wJvVx8NmnZIjc2DdjmxOu0xZWA&amp;cs_source=review_comment"><picture><source media="(prefers-color-scheme: dark)" srcset="https://storage.googleapis.com/coderabbit_public_assets/review-stack-buttons-v1/explain-change-dark.svg"><source media="(prefers-color-scheme: light)" srcset="https://storage.googleapis.com/coderabbit_public_assets/review-stack-buttons-v1/explain-change.svg"><img src="https://storage.googleapis.com/coderabbit_public_assets/review-stack-buttons-v1/explain-change.svg" alt="Explain Change →" height="32"></picture></a>

<!-- review_stack_entry_end -->
<!-- recent_review_status_start -->

Architecture findings still apply to this revision. See Security Architecture Review.

<!-- recent_review_status_end -->
<!-- walkthrough_start -->

<details>
<summary><strong>Summary</strong></summary>
<dl>
<dd>
<br>

<!-- This is an auto-generated comment: release notes by coderabbit.ai -->

Adds opt-in browser project switching and project handles. Switching needs separate write approval. Switching verifies the target before ending the source; failures keep the current project. Capacity overflow returns 409 `browser_switch_capacity`. Cookie operations share a Web Locks lease. Project creation accepts optional handles. `make build` embeds assets from `make browser-build`; only `.gitkeep` is tracked. Without assets, `go build` returns 503 `browser_unavailable`. Renovate asset workflow removed; CI builds assets first. Author reports 427 browser tests passed; CI unverified.

<!-- end of auto-generated comment: release notes by coderabbit.ai -->
The changes update browser asset generation and embedding, add project handles and browser-session renewal and switching, and adjust review presentation, project-data refresh, and API validation. Tests cover browser-session flows, response validation, and query-refresh behavior.

**Changes: Browser asset generation**

|Layer / File(s)|Summary|
|:---|:---|
|**Asset generation and embedding** <br> `.github/workflows/ci.yml`, `.github/workflows/renovate-browser-assets.yml`, `.gitignore`, `docs/browser-guide.md`, `docs/development.md`, `internal/webui/*`, `webapp/vite.config.ts`|CI and native smoke builds generate browser assets before embedding them. Generated files are ignored except for `.gitkeep`, and the Renovate asset-commit workflow is removed. The embed directive and test support builds where browser output is absent. Documentation describes generated assets and direct Go builds without them.|

**Project handles and browser sessions**

|Layer / File(s)|Summary|
|:---|:---|
|**Project handles and resolution** <br> `internal/core/project_handles.go`, `internal/server/server.go`, `internal/server/project_handle_test.go`, `webapp/src/api.ts`, `webapp/src/api.test.ts`, `webapp/src/types.ts`|Project creation accepts an optional handle, checks conflicts, and returns the assigned handle. Project reads and lists include handles. Client validation and tests cover handles, canonical identity, and publication slugs.|
|**Session routes and cookie coordination** <br> `docs/local-api.md`, `internal/server/server.go`, `internal/server/browser_project_switch_test.go`, `internal/server/browser_session_handlers_test.go`, `internal/server/browser_session_renewal_test.go`, `internal/core/browser_project_switch.go`, `internal/core/browser_project_switch_test.go`, `webapp/src/api.ts`, `webapp/src/api.test.ts`|The server registers session renewal and switching routes. The API validates session project options and serializes session creation, switching, and logout through a browser lock. Integration tests cover session behavior, renewal, request validation, and cookie capacity.|
|**Session controls and browser verification** <br> `webapp/src/App.tsx`, `webapp/src/App.test.tsx`, `webapp/src/api.test.ts`, `webapp/src/workspace.tsx`, `tools/packagedsmoke/browser.mjs`|The connection form adds project-switching consent. The workspace adds project selection, switch and disconnect controls, and disambiguated project labels. Tests cover cookie-lock leases, serialized two-tab switches, failed switches, and disconnect retries.|

**Review presentation and proof**

|Layer / File(s)|Summary|
|:---|:---|
|**Operational proof validation and display** <br> `webapp/src/types.ts`, `webapp/src/api.ts`, `webapp/src/App.tsx`, `webapp/src/api.test.ts`|Review findings can include validated operational proof. The UI displays proof notes, resolution times, and actor IDs. Tests cover operational proof and longer CLI titles.|
|**Review-group labels and merged styling** <br> `webapp/src/App.tsx`, `webapp/src/styles.css`|Review queue rows display configured group labels. Merged pulls use dedicated badge and row styling, including focus-visible controls.|

**Project data refresh**

|Layer / File(s)|Summary|
|:---|:---|
|**Event-driven query refresh** <br> `webapp/src/project-event-types.ts`, `webapp/src/project-metadata.ts`, `webapp/src/project-live.test.ts`, `webapp/src/presentation.test.tsx`|Presentation changes invalidate worker lists. Worker renames refresh worker queries, and import and job-summary events refresh additional views. Worker continuation queries refresh for full refreshes and worker lifecycle events. Tests cover these refresh paths.|

**Presentation settings**

|Layer / File(s)|Summary|
|:---|:---|
|**Presentation validation and settings** <br> `webapp/src/presentation.ts`, `webapp/src/presentation.test.tsx`|Tests cover merged-theme defaults, optional presentation fields, draft preservation, and CSS tokens. The contrast check separates foreground and focus validation while retaining the merged-family focus exception. Retained-name validation accepts strings up to 4096 encoded bytes.|

**API response validation**

|Layer / File(s)|Summary|
|:---|:---|
|**Paging and project-map response checks** <br> `webapp/src/api.ts`, `webapp/src/api.test.ts`, `webapp/src/project-map-api.test.ts`|Job-detail and note-page tests cover validation and paging cases. Project-map tests cover section data in catalogue, detail, and revision responses, including rejection of section responses with missing or null links.|

<!-- change_assessment_start -->
**Estimated code review effort:** 4 (Complex) | ~50 minutes

<!-- change_assessment_commit:"9b4959fe559af0dc8d95143a83e382b1a25ed0af" -->
<!-- change_assessment_priority:{"version":1,"urgency":"p2","manual":false} -->
**Change:** Feature
<!-- change_assessment_end -->

### Sequence Diagram(s)

```mermaid
sequenceDiagram
  actor User
  participant App
  participant Api
  participant WebLocks
  participant Server
  User->>App: Select authorized project
  App->>Api: Request session switch
  Api->>WebLocks: Acquire exclusive cookie lock
  Api->>Server: Send switch request
  Server-->>Api: Return target session
  Api-->>App: Provide validated session
  App->>Api: End source session
```

**Suggested reviewers:** `dot`

</dd>
</dl>
</details>

<!-- walkthrough_end -->
<details>
<summary><strong>Merge Risk:</strong> <strong><picture><img src="https://storage.googleapis.com/coderabbit_public_assets/review-comment-icons-v1/risk-unassessed-16.svg" width="16" height="16" align="absmiddle" alt=""></picture> Minimal</strong> · up to <code>9b495</code> · assessed changes only</summary>
<dl>
<dd>
<br>

<!-- final_review_risk_start -->
<!-- final_review_risk_label
**Merge Risk:** **⚪ Minimal** · up to `9b495`
-->
<!-- final_review_risk_coverage:{"sourceCommitId":"9b4959fe559af0dc8d95143a83e382b1a25ed0af","coveredCommitId":"9b4959fe559af0dc8d95143a83e382b1a25ed0af","kind":"reviewed","pathFiltersExcludedFiles":true} -->

Path filters excluded changed files. This rating applies only to the assessed changes.

[View Merge Risk details in Change Stack](https://app.coderabbit.ai/change-stack/FireController-FireDevOps/FireController/pull/170/overview?scope=ghh_OusAJGA4HG8ljoOV0wJvVx8NmnZIjc2DdjmxOu0xZWA)
<!-- final_review_risk_end -->

</dd>
</dl>
</details>

<details>
<summary><strong>Security architecture risk:</strong> <strong><picture><img src="https://storage.googleapis.com/coderabbit_public_assets/review-comment-icons-v1/risk-high-16.svg" width="16" height="16" align="absmiddle" alt=""></picture> High</strong> · up to <code>9b495</code> · Partial coverage</summary>
<dl>
<dd>
<br>

<!-- architecture_review_start -->
<!-- architecture_review_label
### Security Architecture Review

**Security architecture risk:** **🟠 High** · up to `9b495`
-->

<!-- architecture_review_partial_coverage -->

This rating uses incomplete evidence for repository context, blast radius, architecture impact, and source inspection. If a security risk limit applies, automatic approval requires a complete assessment.

fcd now lets a still-valid browser session renew without the original credential, including a default read-only session that never opted into project switching. That replaces the documented 24-hour cutoff with a renewable window. Renewal does not add project grants or browser permissions, and revoking the relevant access still stops authorization. A failed sign-out during project switching can also leave access in the original browser profile to a project the tab no longer tracks. Reload already-open tabs after upgrading fcd; a reload addresses bundle compatibility, not leftover cookies. If the original browser context cannot sign out, clear the affected profile’s site data or revoke the underlying access. Build browser assets before compiling fcd if the binary is meant to serve the UI.

This update could not fully reassess earlier architecture findings. See [earlier review 1](https://github.com/FireController-FireDevOps/FireController/pull/170#pullrequestreview-6312985215), [earlier review 2](https://github.com/FireController-FireDevOps/FireController/pull/170#pullrequestreview-6312645012).

**Architecture findings**
- **Major · security · observed:** A valid browser session can extend project access beyond the original 24-hour deadline without a fresh bearer exchange. This includes sessions created with neither write approval nor switching opt-in. The new API text documents renewal and its capability ceilings, but the browser guide still promises a 24-hour absolute lifetime. core.Store checks the incoming expiry, credential revocation, and current access, then sets a new expiry from the renewal time. Repeating renewal before expiry keeps existing read access and any originally permitted actions that current grants still allow. Enforce the original deadline in core.Store, or explicitly change the lifetime contract.
- **Minor · security · observed:** Keeping the source cookie until the target is verified gives a failed switch a recovery path, but the webapp does not retain ownership of unconfirmed cleanup. After adoption it drops the source selector; after a switch that may have set a target cookie but was not adopted, it drops the target selector. In both branches it discards DELETE failures. If expiration did not take effect, a later Disconnect expires only the currently tracked cookie. The untracked cookie retains its project authority until it expires, is cleared or evicted, or loses its underlying access. A later successful switch only prunes stale cookies; it does not identify a still-valid orphan. Retain unresolved cleanup selectors for retry.
- **Minor · security · observed:** Without Web Locks, the shipped webapp can restore and read a valid binding but cannot create a new session or Disconnect an existing one. The new error explains the browser requirement, and explicit Disconnect preserves the binding on failure. Opening the service in a different browser, however, does not clear the original browser profile’s cookie. The remaining gap is a same-profile sign-out recovery path or guidance to clear that profile’s site data, without falling back to unlocked cookie writes.
- **Minor · reliability · observed:** Compatibility is still one-way. The new webapp accepts a project response with or without a handle, but head fcd sends a handle on project reads regardless of whether the tab uses a bearer credential or a restored browser session. The merge-base bundle rejects that extra field before it can establish the project binding. Repeating in-app reconnect in the old tab does not help; reloading to fetch the matching bundle does. Preserve the prior response shape for old consumers or make the reload requirement part of the upgrade procedure.

<details>
<summary><strong>Security review details</strong></summary>
<dl>
<dd>
<br>

**Security Blast Radius**
- _observed_ — Switching can reach only projects in the signed set captured at opt-in that still pass current authorization; it is not a route to all projects or all bearer actions. Renewal extends time rather than project or action scope, but it is available even to sessions with no captured alternate projects.

**Security Findings and Attack Paths**
- _observed_ — A caller able to use a still-valid selected cookie in the permitted origin context can retain its existing access beyond the old deadline without presenting the bearer. The route does not revive an expired cookie or remove live grant and credential-revocation checks.

**Trust Boundaries and Controls**
- _observed_ — Renew and switch require exact same-origin requests and a matching instance and selected session. Switch checks the target against both signed grants and live authorization. fcd refuses the switch before writing any cookies if it cannot retain the source, target, and valid siblings within capacity. That refusal does not require the webapp to reconstruct the old jar.

**Public contracts**
- _observed_ — An administrator can request a validated handle at project creation. The availability preflight does not replace the transactional assignment check. Project reads return the handle within existing read scope, and the project collection remains administrator-scoped.

**Dependencies**
- _observed_ — The embedded browser bundle now comes from the locked webapp build rather than checked-in generated files. CI verifies that an actual browser build embeds and that only the asset placeholder remains tracked.

**Service and deployment topology**
- _observed_ — fcd still serves the UI from its embedded filesystem. A binary compiled without generated browser output can start, but browser routes return 503 rather than serving assets from the host filesystem.

**Data and control flow**
- _observed_ — Under the cookie lock, the webapp requests a fresh target selector, verifies the target and its presentation, and persists the new binding before attempting to expire the source. If the switch response is uncertain, it probes the target rather than assuming the cookie write succeeded.

**Resilience and Maintainability Implications**
- _observed_ — Clients sharing a cookie jar must serialize cookie-changing requests. The shipped webapp requires Web Locks for sign-in, switching, and Disconnect, but not to restore a read binding. fcd does not enforce request ordering on behalf of other clients. Renewal replaces the same selector, while DELETE only expires the browser cookie; if a client violates the serialization contract, a delayed renewal response can undo the cookie expiration. That is outside the supported ordering contract, not a bypass shown in the shipped webapp.
- _observed_ — A capacity refusal leaves the current project usable; freeing capacity in the same jar permits retry. After a cookie has been issued, the fresh selector keeps stale cleanup aimed at the old cookie rather than the successor. It does not guarantee cleanup delivery: direct Disconnect keeps a retryable binding on failure, but switch cleanup has no equivalent retry owner.

**Rollout and rollback**
- _observed_ — CI verifies the embed after generating assets and generates them before native packaging. Outside those lanes, the builder must run the browser build before compiling fcd; Go compilation alone does not verify UI availability. During an upgrade, operators should reload open tabs to load the bundle served by the upgraded daemon before retrying a project connection.

</dd>
</dl>
</details>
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
|         Title check        | ![Passed](https://storage.googleapis.com/coderabbit_public_assets/pre-merge-checks-passed.svg) | The title "Checkpoint browser UI and packaging" is partially related to the changeset. The changes cover browser project switching, cookie locking, project handles, embedded browser asset builds, pack… |
|      Description check     | ![Passed](https://storage.googleapis.com/coderabbit_public_assets/pre-merge-checks-passed.svg) | The description states the purpose (browser half of `#144`, stacked on the core/API/CLI/MCP slice) and lists the areas covered: browser validator, project responses, session endpoints, embedded assets, … |
|     Linked Issues check    | ![Passed](https://storage.googleapis.com/coderabbit_public_assets/pre-merge-checks-passed.svg) | Check skipped because no linked issues were found for this pull request.                                                                                                                                  |
| Out of Scope Changes check | ![Passed](https://storage.googleapis.com/coderabbit_public_assets/pre-merge-checks-passed.svg) | Check skipped because no linked issues were found for this pull request.                                                                                                                                  |

<details>
<summary><strong>Full details: Title check</strong></summary>
<dl>
<dd>
<br>

**Explanation**

The title "Checkpoint browser UI and packaging" is partially related to the changeset. The changes cover browser project switching, cookie locking, project handles, embedded browser asset builds, packaging smoke tests, and CI changes. The title names the browser UI and packaging work, but does not name the main functional changes (project switching, handles, or the embed/build restructuring). It is specific enough for a reviewer to see the scope, so it is not vague or off-topic.

</dd>
</dl>
</details>

<details>
<summary><strong>Full details: Description check</strong></summary>
<dl>
<dd>
<br>

**Explanation**

The description states the purpose (browser half of `#144`, stacked on the core/API/CLI/MCP slice) and lists the areas covered: browser validator, project responses, session endpoints, embedded assets, packaging, and CI build changes. It gives verification steps: TypeScript and 427 browser tests, a production Vite build, and targeted Go compilation. The template asks for a 'What and why' section and a 'How it was checked' section. The 'What and why' content is brief and does not explain the motivation beyond the stacking reference. The 'How it was checked' section has the required content but no screenshots, and the template says visual changes need before and after screenshots at desktop and phone widths. The PR adds visible UI features (project selector, merged-review badges and styling), so the missing screenshots are a gap. The description is mostly complete, so the check passes.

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
- **Branch**: [reslice-09b-checkpoint-browser](<https://github.com/FireController-FireDevOps/FireController/tree/reslice-09b-checkpoint-browser>)
- **File**: [.coderabbit.yaml](<https://github.com/FireController-FireDevOps/FireController/blob/9b4959fe559af0dc8d95143a83e382b1a25ed0af/.coderabbit.yaml>)
- **Commit**: [9b4959f](<https://github.com/FireController-FireDevOps/FireController/commit/9b4959fe559af0dc8d95143a83e382b1a25ed0af>)
- **Layers**: Repository YAML
- **Review profile**: ASSERTIVE
- **Plan**: Advanced
- **Run ID**: `d149f7fa-13fb-44d6-9727-fdfbd3b40862`

</dd>
</dl>
</details>

<details>
<summary><strong><picture><source media="(prefers-color-scheme: dark)" srcset="https://storage.googleapis.com/coderabbit_public_assets/review-comment-icons-v1/git-commit-horizontal-dark.svg"><img src="https://storage.googleapis.com/coderabbit_public_assets/review-comment-icons-v1/git-commit-horizontal.svg" width="16" height="16" align="absmiddle" alt=""></picture> Commits</strong></summary>
<dl>
<dd>
<br>

Reviewing files that changed from the base of the PR and between 1e337730016ac4d8f5b95ee1181d1c78a9db076d and 9b4959fe559af0dc8d95143a83e382b1a25ed0af.

</dd>
</dl>
</details>

<details>
<summary><strong><picture><source media="(prefers-color-scheme: dark)" srcset="https://storage.googleapis.com/coderabbit_public_assets/review-comment-icons-v1/file-minus-corner-dark.svg"><img src="https://storage.googleapis.com/coderabbit_public_assets/review-comment-icons-v1/file-minus-corner.svg" width="16" height="16" align="absmiddle" alt=""></picture> Files ignored due to path filters: 6</strong></summary>
<dl>
<dd>
<br>

* `internal/webui/assets/.gitkeep` is excluded by `!internal/webui/assets/**`
* `internal/webui/assets/assets/flame-ember-Co5OdILT.svg` is excluded by `!**/*.svg`, `!internal/webui/assets/**`
* `internal/webui/assets/assets/index-CwKUBjls.css` is excluded by `!**/assets/index-[0-9a-z_-][0-9a-z_-][0-9a-z_-][0-9a-z_-][0-9a-z_-][0-9a-z_-][0-9a-z_-][0-9a-z_-].css`, `!internal/webui/assets/**`
* `internal/webui/assets/assets/index-DUPAu9tj.js` is excluded by `!**/assets/index-[0-9a-z_-][0-9a-z_-][0-9a-z_-][0-9a-z_-][0-9a-z_-][0-9a-z_-][0-9a-z_-][0-9a-z_-].js`, `!internal/webui/assets/**`
* `internal/webui/assets/index.html` is excluded by `!internal/webui/assets/**`
* `internal/webui/assets/third-party-licenses.txt` is excluded by `!internal/webui/assets/**`

</dd>
</dl>
</details>

<details>
<summary><strong><picture><source media="(prefers-color-scheme: dark)" srcset="https://storage.googleapis.com/coderabbit_public_assets/review-comment-icons-v1/file-plus-corner-dark.svg"><img src="https://storage.googleapis.com/coderabbit_public_assets/review-comment-icons-v1/file-plus-corner.svg" width="16" height="16" align="absmiddle" alt=""></picture> Files selected for processing: 31</strong></summary>
<dl>
<dd>
<br>

* `.github/workflows/ci.yml`
* `.github/workflows/renovate-browser-assets.yml`
* `.gitignore`
* `docs/browser-guide.md`
* `docs/development.md`
* `docs/local-api.md`
* `internal/core/browser_project_switch.go`
* `internal/core/browser_project_switch_test.go`
* `internal/core/project_handles.go`
* `internal/server/browser_project_switch_test.go`
* `internal/server/browser_session_handlers_test.go`
* `internal/server/browser_session_renewal_test.go`
* `internal/server/project_handle_test.go`
* `internal/server/server.go`
* `internal/webui/webui.go`
* `internal/webui/webui_test.go`
* `tools/packagedsmoke/browser.mjs`
* `webapp/src/App.test.tsx`
* `webapp/src/App.tsx`
* `webapp/src/api.test.ts`
* `webapp/src/api.ts`
* `webapp/src/presentation.test.tsx`
* `webapp/src/presentation.ts`
* `webapp/src/project-event-types.ts`
* `webapp/src/project-live.test.ts`
* `webapp/src/project-map-api.test.ts`
* `webapp/src/project-metadata.ts`
* `webapp/src/styles.css`
* `webapp/src/types.ts`
* `webapp/src/workspace.tsx`
* `webapp/vite.config.ts`

</dd>
</dl>
</details>

<details>
<summary><strong><picture><source media="(prefers-color-scheme: dark)" srcset="https://storage.googleapis.com/coderabbit_public_assets/review-comment-icons-v1/file-no-changes-dark.svg"><img src="https://storage.googleapis.com/coderabbit_public_assets/review-comment-icons-v1/file-no-changes.svg" width="16" height="16" align="absmiddle" alt=""></picture> Files with no reviewable changes: 1</strong></summary>
<dl>
<dd>
<br>

* .github/workflows/renovate-browser-assets.yml

</dd>
</dl>
</details>

</dd>
</dl>
</details>
</h6>

<!-- recent_review_end -->
