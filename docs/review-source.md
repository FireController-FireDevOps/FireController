# Source Refresh and Observed Policy

A [retained lane audit](review-lane-diagnostics.md) reads the last saved source frame without refreshing it. Treat its timestamps and unknown rows as scope and freshness limits, not as proof of current provider state.

## Implemented boundary

Operation and selection clients request original parent comparison details with `X-FC-Source-Refusal: v4`. When supplied, the client checks the selected or ancestor PR identity, parent identity and both observed commits against the hold reason. An older response may omit these details. In that case a generic parent mismatch cannot identify the original failing link. Inspect the current chain before acting.

An explicit source refresh reads the selected GitHub PR and only the repository and actual published base-branch parent needed to identify its comparison. It durably queues the operation before provider work starts. A short default wait returns the completed result in the original call when possible; only work that remains pending returns an operation receipt. It does not request a review, invoke the CLI, inspect allowance or download completed review captures. Ordinary operation and assessment reads use stored records without contacting GitHub.

In stacked mode, parent identity comes from a unique open same-repository PR whose published head branch matches the selected base branch. Queue position supplies no repository dependency identity. A complete empty parent inventory holds as `parent_unavailable`; an ambiguous bounded candidate inventory holds as `parent_ambiguous`, including a valid partial candidate page. Neither case causes an extra fetch or a queue-order fallback. A moving parent or a parent head different from the observed base remains held. Native execution additionally refuses draft PRs; explicit source observation remains available for them.

For a `parent_moved` hold, compare the selected parent head with the observed base and verify the published base branch. The `settings.review.base_repair` setting is registered, but automatic base repair is not implemented; changing its value cannot resolve this hold. If the PR already contains the selected parent head and GitHub still reports a stale base, an authorized owner can manually reapply the PR's existing base branch. If the parent head is missing, follow the project's authorization and active-review rules for updating the branch. Request a new source refresh with the current head and configuration revision and a new key, as described in [Request and recovery](#request-and-recovery). A source refresh does not authorize a push or a base change.

The observed-policy assessment applies current local channel requirements and finding obligations to that stored source comparison. Its source observation time and policy evaluation time are separate. It is an as-of assessment, not a guarantee that GitHub has remained unchanged, a required-CI result or a merge-readiness verdict. The [captured-comparison assessment](review-controls.md#captured-comparison-assessment) remains available for inspecting a particular historical native capture.

## Request and recovery

`POST /api/v1/projects/{project_id}/reviews/source-refreshes` requires project write access, an idempotency key and required `expected_configuration_revision`, `pull_number` and `head_sha`. Optional `include_ci: true` additionally collects [required CI](review-ci.md); optional `include_readiness: true` collects CI plus [review-state facts for readiness](review-readiness.md). Omitting both retains source-only behavior. The PR must be in the configured queue, and the expected revision and head are assertions. The service never substitutes a different target. The HTTP handler waits up to two seconds by default. A completed or held operation returns its compact outcome with HTTP `200`. If work remains pending, HTTP `202` returns its original queued receipt containing ID and revision. The optional `Prefer: wait=N` header selects zero through sixty seconds: zero returns immediately, while a longer explicit wait can return the result without another model-facing call. The supported wait preference follows the purpose of the [HTTP wait preference](https://www.rfc-editor.org/rfc/rfc7240.html#section-4.3); it is result-collection metadata, not part of the idempotent action request.

Retain the original request, key and profile binding until its outcome is known. Exact-key replay preserves the original action and internal receipt; its wait can return the current completed outcome without another provider read. Compatible queued or running requests from the same project, actor and worker can share one operation; changing repository, PR, asserted head, source configuration, capability or either observation option prevents that coalescing. The queue admits at most 64 active refreshes instance-wide and 16 per project. A capacity refusal starts no provider work.

`GET /api/v1/projects/{project_id}/reviews/source-refreshes/{refresh_id}` returns stored state and, for a completed refresh, the exact observed repository, PR, candidate, base and effective parent. States are queued, running, completed and held. A source mismatch, unavailable provider or changed authorization holds the operation with a safe reason. A failed refresh preserves earlier completed observations and their age. Reads do not restart failed work.

A bounded pool of four source workers runs independently of review dispatch, with at most one provider read in flight per project. Claim selection cycles through eligible project IDs and takes the oldest queued operation within each project. A shared cancellable claim guard covers only local selection and claim, never provider reads or completion. A project's slow read therefore cannot occupy every slot or force another project behind its entire backlog. Four occupied slots can still make another project wait for capacity; this is bounded local concurrency, not a fleet throughput guarantee.

Repository and PR reads share a fifteen-second provider budget and run outside database transactions. Including CI gives the combined refresh a thirty-second aggregate budget, while its source phase remains bounded to fifteen seconds. Readiness collection has a forty-five-second aggregate budget and the same fifteen-second source bound. Interrupted running reads can be queued again at restart because they perform no external mutation. Startup recovery runs once before the pool; shutdown or a fatal worker failure cancels and joins the whole pool before releasing ownership or closing the database. An installation without configured provider capabilities starts no source polling loop.

Transient local storage admission overload does not stop the worker. It retries local work with cancellable exponential backoff from 100 ms to one second, preserving each transaction's two-second bound. After the provider read finishes, retries retain that exact result and repeat only the guarded completion transaction, rechecking current access and source configuration. Clearing contention therefore completes or holds the running operation without another provider read or a daemon restart. Other persistence failures remain fatal; shutdown may leave interrupted reads for normal startup recovery. This internal worker behavior does not add retries to agent requests or provider calls.

Waits subscribe to bounded per-operation completion notifications outside database transactions. Expiry or cancellation releases the subscription without cancelling the queued action or acknowledging anything. The result is reauthorized before it is returned.

The service checks the original actor's access, stable repository binding and operator capability before fetching and before recording its result. Source applicability binds capability, mode, channels, the queue prefix through the selected target, and the unchanged queue-enrollment status of its actual published parent. Adding or removing that parent from the queue holds the observation; a parent that remains outside the queue is valid. Unrelated suffix edits and execution pause changes preserve in-flight and completed source observations. Current authorization and relevant binding changes still hold work; these checks grant no review dispatch authority. Original source, CI/readiness observations and timestamps stay retained while assessments apply current local policy.

## Local assessment

`GET /api/v1/projects/{project_id}/reviews/source/{pull_number}/policy` requires project read access and accepts no query parameters. It evaluates the latest completed source observation and current policy in one authorized database snapshot. Missing source is explicit rather than an empty passing assessment. A changed repository, capability or source configuration holds the old observation; changing only the execution pause preserves it.

The response identifies the refresh, exact target, current configuration and policy revisions, source observation time and evaluation time. Each required channel reports [retained native PR/channel completion](reviews.md#retained-native-channel-completion) and pending evidence. All required channels need finalized native captures and satisfied finding obligations; pending evidence across every retained head dominates completion. The observed source can move without erasing earned completion, while captured anchors still identify only the original reviewed code. Imported history supplies no native credit. Missing channel policy is unconfigured. None of these states authorizes a merge.

## Bound agent tools

The CLI and MCP add an `action` for a held refresh. An immediate terminal result and a later read of that operation use the same explanation. A queued receipt keeps its original shape. When a policy channel is held, the client explains pending work first, then missing coverage, then incomplete rounds. A channel can be complete while a separate route still holds the PR.

The CLI uses its selected private profile:

```sh
fc reviews source-refresh --pr 8 --head SHA --expect-config 2 --key retained-action-key
fc reviews source-operation REFRESH_ID
fc reviews source-assess --pr 8
fc reviews source-refresh --pr 8 --head SHA --expect-config 2 --key retained-ci-key --ci
fc reviews ci-assess --pr 8
```

Source refresh additionally accepts `--wait-seconds N` from zero through sixty; omitted means two seconds. The client request budget is five seconds for waits of zero through two seconds, or the selected wait plus five seconds above two. The CLI outer budget is the greater of that request budget and fifteen seconds, shared with identity bootstrap. Other commands retain their normal deadline.

The equivalent MCP tools are `review_source_refresh`, `review_source_refresh_read` and `review_source_policy_assess`. The refresh tool accepts optional `wait_seconds` with the same two-second default and the same endpoint-specific range of 0–60, plus optional `include_ci` and `include_readiness`. MCP preserves this service limit and allows bounded identity/response headroom; any earlier host deadline remains authoritative. `review_source_ci_assess` reads retained CI facts independently of review policy. Refresh is an explicit mutation that schedules provider reads; the other tools are provider-free reads. There is no automatic polling, generated retry key, implicit project selection or per-command queue refresh. Read tools use the normal five-second client request deadline. Source refresh uses the same client request budget as the CLI; the MCP outer dispatch budget adds ten seconds for identity bootstrap, for a total of at least fifteen seconds. After bootstrap, result collection fits the remaining deadline and preserves a five-second response margin. A receipt means accepted for background work, not completed.

## Proof and limits

See the historical [proof record](records/review-source.md#proof-and-limits).

## Contention recovery proof

See the historical [proof record](records/review-source.md#contention-recovery-proof).

## Project fairness proof

See the historical [proof record](records/review-source.md#project-fairness-proof).

## CI reader identity boundary

The low-level test-merge reader independently reads the exact base branch before and after inspecting the merge object. A verified merge has exactly two distinct parents bound to the selected head and that stable branch tip. `BaseSHA` retains the pull request's observed `base.sha`; `MergeBaseParentSHA` separately records the bound branch parent, which may differ when the pull response's base SHA lags. Pending/conflicting merge observations do not fetch branch or merge objects. All reads share the existing fifteen-second and byte budgets. A missing, moving or mismatched branch cannot establish merge identity.

A classic-protection 404 followed by an exact branch summary with `protected: true` returns an observed `unproven` result with reason `classic_absence_unproven_ruleset_branch`. That summary can include ruleset protection and establishes neither classic absence nor its strictness/check origins. Empty protection summaries do not upgrade it to complete authority. Malformed or mismatched branch responses remain errors; explicit unprotected branches still require complete applicable-rule collection. These readers do not independently establish required-CI success or merge readiness.

Actual HTTP regression fixtures reproduced both failures before correction. Focused candidate checks passed normal/race in 0.260/4.192 seconds; required-authority checks passed in 0.180/1.328 seconds. The complete provider race suite passed in 27.535 seconds, with scoped vet and formatting checks. The proof covers stale PR base SHA, branch movement/shape/escaping, ambiguous protection, privacy, shared budgets and cancellation; it does not claim a live provider snapshot or installed deployment.

Retained source operations and policy assessments validate each timestamp independently. Revisions and immutable source bindings order facts; host wall-clock corrections do not invalidate an otherwise valid retained record. HTTP client regressions reproduced read, completed POST and assessment rejection under a backward clock step, then passed without changing returned timestamps or weakening malformed-timestamp refusal. Source client/CLI/MCP race groups passed in 7.024/1.586/1.645 seconds, with scoped vet.
