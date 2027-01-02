# Waiting for CI

Use `reviews ci-wait` or MCP `wait_for_ci` to wait quietly for required CI on up to twenty PRs in the bound project. A target supplies its PR number and may supply a full expected head SHA. A PR-only target pins the first fresh observed head and base inside its subscription; it does not use a stored queue head. Each `pull_number` must be unique within the batch and within the inclusive range `1–2147483647`; an optional full base SHA pins the base immediately. With an explicit head but no explicit base, the watch pins the first freshly observed matching base. A later comparison change returns `superseded`, rather than crediting results for different code. Fresh supersession is retained for that subscriber until delivery, even if a later refresh fails or observes the original source again. Once this subscription has a fresh observed head/base mismatch, a newer CI refresh request does not keep that superseded comparison waiting; older cached observations cannot supply this decision.

The underlying `POST /api/v1/projects/{project_id}/reviews/ci/watch` API requires bearer-based project read access and a configured GitHub observation capability. A read-only browser session is insufficient: its project read grant does not permit this POST route. The watch remains a bounded read and does not request reviews or rerun CI. The one thing it can leave behind is the [result message](#the-result-after-a-wait-ends) below.

```sh
fc reviews ci-wait 42
fc reviews ci-wait --target 42:FULL_HEAD_SHA --target 43:FULL_HEAD_SHA:FULL_BASE_SHA --wait-seconds 300
```

With a shell, run one bounded CLI wait in the background and keep doing useful work instead of polling or spawning repeated wait workers. Use full head and base SHAs for an already known comparison. `--wait-seconds` defaults to 300 and accepts 0–900; use `reviews ci-wait --help` on the installed client. Without a shell, use MCP `wait_for_ci`; each call waits at most 90 seconds, and `wait_capped` marks a shortened request. A returned MCP result ends that watch. A shell handle is not a notification. Use your host's verified completion delivery if you need the shell result while doing other work.

## The result after a wait ends

A wait that ends before CI settles is remembered for 24 hours, so there is no need to start another one just to hear the result: the worker gets it as an [inbox message](review-notifications.md#ci-results), once, when CI settles on that head. This needs a worker identity with write access and a queued open PR whose current head is the one waited for. It covers a wait that timed out, was cancelled or lost its connection, over the CLI or MCP. A check with `--wait-seconds 0` is not a wait. If a result for that head was already announced before the wait started, the worker gets that one, marked with its time, unless they already have it, and a later change still follows. A wait that returned the result sends nothing more. A new head, a merge or a close ends it.

## What counts as a result

A GitHub Actions `pull_request` run identifies the event family, not whether the triggering action edited metadata or changed what was tested. A PR-edit webhook is a refresh hint, not proof that any particular run or failed check came from that edit. If provenance is missing, treat the trigger cause as unknown and leave the existing CI verdict or refusal intact. A matching head SHA, nearby edit timestamp, skipped job, or similar run title is not proof of metadata-only failure. Do not dismiss a required red on that basis.

One case can be proven. A failed target carries `failed_without_code_change: true` and that phase when every failed required check is the first attempt of a new run, the same workflow had already passed on the same head, and FireController had recorded that head's CI pass against the same base. The target still counts as failed and still blocks the merge; the label only says to look at the edit or an unreliable check before the code. Without the label, treat the failure as real. [Failed without a code change](review-notifications.md#ci-results) covers the matching inbox message.

In FireController’s own Actions workflow, `ready_for_review` and ordinary PR updates such as `synchronize` use separate cancellation groups. A newer commit can supersede the comparison watched by `ci-wait` while the older ready-for-review run continues using a runner. A run still being active does not make it applicable to the newer commit; match its recorded head and base before treating it as current work.

Each target also reports open findings routed to that PR from other PRs as `incoming_routes_pending`, the PR's own accepted findings without a fix as `own_pending_fixes`, and its own findings with no decision yet as `own_undecided_findings`, all independent of the CI result. `hosted_review_running` says a push now would stop a [running Hosted review](review-execution.md#hosted-reviews-lost-to-a-pr-change). See [routed-finding agent attention](review-routes.md#agent-attention) and [pending-fix agent attention](review-controls.md#agent-attention-for-pending-fixes).

When the required [merge gate](github-merge-gate.md) check has not passed, a client sending `X-FC-Merge-Gate-Hold: 1` also receives `merge_gate_hold`, which says why from the same review reasons the gate evaluates. For example, it might say `held: required reviews are still due`. It says `not on the review queue, so the merge gate does not assess it`, or gives the last gate reason for that head and base branch once review work is settled. If no reason is available, it points to GitHub's test merge. A stacked PR is told that the gate only assesses PRs based on the default branch, so its base must change once the PRs below it have merged; any review hold follows. The head alone can show a missing check or a pending status that points to the test merge. The [source readiness](review-execution.md) read returns the same field. The read runs after the wait and is best effort. It never changes the CI verdict or what the gate posts. Bound CLI and MCP clients send the header.

The default gate comes from the repository's final merge branch, represented by GitHub's default branch. For a stacked PR targeting an unprotected feature branch, this selects the final branch's required contexts while checking the PR's actual head/base or verified test merge. It does not claim the PR was tested against the final branch. Optional preview and deploy workflows do not join the required gate unless that gate requires them; explicit workflow selection below supplies early attention only. The ordinary stored [CI assessment](review-ci.md) continues to describe its selected PR base; the watch reports its distinct `gate_ref` explicitly.

FireController's own same-repository stacks can also return the light `stack-validate` check when the default `validate` context is unresolved. The read binds the native Actions job and its current attempt to the current verified merge, PR number, and base ref. A light result reports the actual stack base as `gate_ref` and the tested synthetic merge as its CI commit. `stack-validate` stands in for `validate` only; the default branch's other required checks (such as `Develop contains head`) keep their ordinary verdicts beside it, and the result passes only when all pass. The `FireController review gate` is left out because it judges only PRs into the default branch. Protected `main` and `develop` targets still use the ordinary `validate` observation. The source CI assessment and merge policy make their own required-check decisions.

By default, one call returns when any target passes, fails, closes or is superseded, or when a verified empty gate returns `unconfigured`. Missing results and unknown requirements remain pending with an explicit reason; neither becomes a pass. A proven failure of an applicable required check ends the watch as failed even when another required check is missing; the result retains both failure and unproven counts. A changed or otherwise unproven comparison cannot establish failure. The exception is positively bound head CI under non-strict required-check authority: a proven merge-base mismatch can keep its merge state `unproven` while an independently proven failed required check still produces `failed`, even when another required check is missing. This grants no failure credit to other unproven comparisons. A failed commit status that GitHub Actions posted without a check run of its own, such as `Develop contains head`, is a report about something else: it does not end the wait while the head's own workflow runs are still going. Results include actual observed comparison, gate, CI commit, counts and bounded required-check details. Current workflow, attempt and check identities follow the existing [CI proof rules](review-ci.md#current-workflow-identity). The outer `state` identifies the wake condition and can be `passed` while other targets remain pending. CLI/MCP add `all_targets_passed`, which is true only for a nonempty batch where every target passed; inspect `targets` for individual outcomes. Passing CI does not authorize merging or imply review completion.

For pending stack checks on a test merge, the display requires an observed head matching the requested head and an observed base matching any supplied base. If that comparison is missing or different, the display reports `not_observed` and preserves the raw result.

To continue observing after a passed or failed target, copy its `observation_key` into that target's optional `after_observation_key` to wait quietly for changed proof. Keys are omitted until a validated observation is available. Keep the original head/base pins. If the initial request omitted `base_sha`, send the returned `observed_base_sha` as `base_sha` on the next watch alongside the observation key; copying only the original target would allow the new subscription to pin a newer base:

```sh
fc reviews ci-wait --target 42:FULL_HEAD_SHA:FULL_BASE_SHA --after-observation 42:OBSERVATION_KEY --wait-seconds 300
```

Repeat `--after-observation PR:KEY` for each selected baseline. MCP `wait_for_ci` accepts `after_observation_key` in the corresponding target object. For any CLI, MCP or HTTP target with an observation key, the original `head_sha` and an explicit `base_sha` are required. Copy the resolved `head_sha` and `observed_base_sha` from a PR-only response before rearming; PR-only rearming is refused. An identical fresh passed or failed result preserves the freshly observed target state, counts, check identities, observation time and key, and adds `waiting_for_change:true`. Its unchanged verdict no longer wakes the call, so the outer state stays `pending` unless another target wakes it. Changed terminal proof or selected workflow failure attention wakes normally. Closure, source supersession and an unconfigured gate always wake. A newer CI-only hint does not erase fresh closure; a PR metadata hint can represent reopening and requires a fresh source observation. At quiet expiry, an unchanged passed target still reports `state:passed` with `waiting_for_change:true`; `all_targets_passed` can therefore be true while the outer state is `pending` and `timed_out:true`. Those are observed passing facts, not a guarantee that CI remains passed afterward.

This is one bounded wait for terminal results, not a continuous readiness subscription. A newly pending check does not itself wake the call or retain a passing target state. While the call remains attached, the shared observer continues until changed terminal proof, selected attention or timeout. A pending-then-pass cycle whose final relevant proof is identical to the supplied baseline stays quiet; no transition history or edge latch is retained. A new relevant run, check or attempt identity changes the key. Return, timeout or cancellation releases the subscription; a later metadata edit still needs a fresh assessment before relying on CI.

This per-call baseline neither reruns CI nor supplies a passing result. Observation keys change with relevant comparison, required context/check/status identities or outcomes, and explicitly selected workflow/job proof, not timestamps or refresh generations. Omitting a baseline retains the default any-terminal behavior.

For early repair attention while the required gate is pending, optionally select stable workflow IDs per target. The API requires exactly one recognized `X-FC-CI-Watch` header, such as `change-v3`, to select workflows, independently of workflow-details headers. MCP/API target `failure_workflow_ids` is an array of 1–16 unique positive integers when supplied; CLI repeats `--failure-workflow PR:ID` for the corresponding `--target`, in any argument order. Obtain IDs from the repository’s GitHub workflow/run metadata. An aggregate gate name cannot identify its owning workflow before a check exists.

```sh
fc reviews ci-wait --target 42:FULL_HEAD_SHA:FULL_BASE_SHA --failure-workflow 42:123456 --wait-seconds 300
```

A proven failed job in an explicitly selected workflow supplies an eligible `attention` wake result; the target stays `state:pending` with its required-gate counts and checks unchanged, and `all_targets_passed:false`. In a batch, the first target in request order with an eligible wake result determines the outer `state`. A prior target may therefore produce outer `passed` even when a later target has workflow failures; inspect every target. `workflow_failures` contains at most one failed job per selected workflow, at most sixteen rows, bound to the exact applicable CI commit, workflow, run and current numbered attempt. A newer completed run that explicitly skips the same uniquely named job does not demonstrate that an earlier execution was repaired. Attention can retain that earlier failure only through a complete chain of such skips for the same workflow event and commit, with a final workflow-run recheck. Missing jobs, ambiguous duplicate names, pending or cancelled execution block that fallback. A newer substantive result supersedes the earlier result, and a rerun always uses its current attempt; failed jobs from an old attempt cannot reappear after a repair. This optional attention does not carry old success into the required gate. Each row supplies `workflow_id`, `run_id`, `run_attempt`, `job_id`, `check_run_id`, `name` and `conclusion`; no job bodies or logs are fetched. This selection adds neither required-gate membership nor a dependency-graph assertion. An already terminal gate, closed PR or superseded source returns its normal result without extra attention.

A positively bound, stable `ci_merge_base_mismatch` can also supply repair attention for explicitly selected workflows on the same pinned PR head. Such a target adds `workflow_attention_basis: head_only_current_comparison_unproven`. Its required gate keeps the mismatch reason, zero check counts, empty checks and no selected CI commit. The failed workflow/run/attempt/job identities are real same-head observations, but the run's base or test-merge comparison is unknown; the surrounding mismatch's PR/live-base hashes are not the run's base. This neither declares current-comparison CI failed nor credits it as passed. It uses the same skipped-job inheritance and final run recheck above, not a scan of unrelated historical failures. A metadata-only green run with absent jobs supplies no proof that earlier failed jobs were repaired. Ordinary waits, other unproven comparisons and old-client selections add no same-head collection.

Current clients with explicit workflow selections request `X-FC-CI-Workflow-Details: 3` alongside `X-FC-CI-Watch: change-v3`. The workflow-details version opts into the historical attention below, the same-head attention above and existing applicable-comparison details. Version `2` retains proven same-head attention but receives no historical rows. Version `1` keeps its original latest-run details and receives no head-only failures or wakeups. Projection happens for each subscriber before choosing attention or comparing change keys, even when subscriptions share one observer; adding a newly capable subscriber requests fresh proof even when its workflow IDs are already selected. Pending applicable targets can include at most sixteen `workflow_observations`, restricted to that caller’s selected workflow IDs and the applicable comparison. Each row states `basis: latest_run_only` and supplies the newest workflow/run/attempt/status/conclusion when known; an absent run supplies no invented identity. These details reuse the collected Actions inventory, add no provider reads and change neither observation keys nor wake/gate behavior. When proven failure attention identifies an earlier execution through the skipped-job rule above, the target omits the whole optional `workflow_observations` group to avoid conflicting run identities; `workflow_failures` still supplies the exact failed execution. An empty failure list does not certify that an earlier module failure was repaired; job execution or successful optional job collection cannot be inferred from these run details. Missing details, including from an older server, remain unknown.

The selected same-head or historical attention mode requires provider support. An unsupported mode is rejected before the watch registers or consumes shared watch capacity.

A selected workflow can also expose one earlier failed job with per-row `basis: historical_same_head_failure_supersession_unproven`. This applies only to the pinned PR head, including the head-only mismatch case. It uses current numbered attempts already read by the existing bounded skipped-job walk; it adds no historical or attempt requests and changes none of that walk’s stopping conditions. For example, GitHub may publish a skipped literal `Build and Test (${{ matrix.module }} / ${{ matrix.partition }})` after earlier expanded module jobs failed. FireController does not infer matrix identity from that template or claim that the older failure still applies to the latest jobs. The row retains the real workflow/run/attempt/job/check identities, while latest-job coverage or supersession and the run’s base comparison remain unknown. A newer exact-name substantive result, including success, pending or cancellation, suppresses that historical candidate; duplicate names supply no association. Malformed, missing or unread attempts cannot add history collection. A final same-head run-inventory recheck is mandatory before exposing historical rows, even when this is the only attention; a moved or failed recheck discards them while preserving independently proven attention and the required gate. All optional work shares the existing forty-second provider budget and thirty-two-attempt bound. Historical attention gives no current failure or success credit and does not reinterpret a metadata-only green run as source validation.

For historical attention, CLI/MCP diagnostics lead with the confirmed job failure on the pinned head. “Supersession unproven” means newer runs have not established whether they reran or replaced that failed job; it does not cast doubt on the original failure. It also does not establish failure of the latest comparison or change the required-gate result.

Known attention also supports `after_observation_key`: retain the same head/base pins and workflow selection. Identical attention stays quiet with `waiting_for_change:true`, preserving the pending target and failure rows; changed proof, including a new failed attempt, wakes the wait. A collection failure or no matching current run supplies no early claim and never erases or upgrades the required-gate result. Absence of `workflow_failures` is not a certificate that no jobs failed.

Selected workflows use the existing shared observer and current numbered-attempt reads. Overlapping subscriptions for a PR have a combined limit of sixteen explicitly selected attention workflow IDs. Required and optional attention collection together retain at most thirty-two numbered attempts within the same forty-second provider budget. Attempts already collected for required CI are reused, and older-run inspection stops as soon as no skipped job remains eligible. Optional collection failures stop further optional fanout and retain normal provider-account backoff without erasing proven gate facts or earlier validated attention. Older-run proof is local to that observation, with no new persisted schema or per-job polling.

CLI and MCP pending targets add a plain diagnostic and `phase`: `not_observed` means the controller has not finished a fresh observation for this watch; `refreshing` means newer facts are requested and older counts are informational; `checks_pending` and `checks_unproven` describe collected GitHub check facts. `observation_unproven` covers a collection whose CI result could not be established. Zero counts before observation do not establish an empty gate. The original `observed_at` dates collected facts when present. A returned response ends this call's subscriptions, so it does not promise a next scheduled check or completion ETA. A pending commit status can keep a required context pending even when its separate check run succeeded; diagnostics identify one actual context and retained status/check IDs without implying a workflow-run association. Known test-merge refusals reuse the existing [CI comparison recovery guidance](review-ci.md#authority-and-candidate). Requested and observed PR base SHAs are not relabeled as the stale merge parent or live branch tip.

Pass only the targets you still want to observe into a subsequent wait, including passed targets with their baseline when awaiting later changes. CLI waits default to 300 seconds and support 0–900 seconds. The typed client requires an explicit `WatchCI` wait duration in seconds (0–900); passing zero requests an immediate observation, not the CLI default. MCP `wait_for_ci` defaults to 90 seconds and shortens longer requests to 90 (the result carries `wait_capped`), so rearm with the returned `observation_key` or use CLI `reviews ci-wait` in a background shell for longer. Zero does not wait for collection and does not reuse cached observations to settle a new subscription. It normally returns pending targets with no observed facts (`not_observed` in client diagnostics); only a fresh observation that completes during this call can appear. Use a positive wait to allow time for fresh CI facts. A quiet expiry returns `timed_out:true` and the real target states; it does not create a durable operation to poll. After identity verification, the client fits the forwarded wait inside its remaining caller deadline, preserving a five-second response margin; the requested duration is an upper bound. A positive HTTP wait starts at handler entry, so scoped authentication and body parsing consume that same selected duration instead of starting another full wait afterward. After a positive wait, the server reserves up to five seconds for the final authorization read and a separate five-second response-write allowance. Earlier client deadlines still apply. Connection establishment before handler entry and response delivery still consume client headroom, and any earlier caller deadline or cancellation remains authoritative. A locally canceled client context or expired response deadline reports an interrupted CI wait without claiming a CI failure or changed comparison. Only a returned `superseded` result establishes observed comparison movement. The interruption diagnostic does not identify who canceled the calling context. Local cancellation or expiry is never automatically retried. Cancellation or return releases this call's temporary subscriptions. Configure a capable MCP host using the [long-wait guidance](agent-client.md#quiet-asynchronous-waiting); a service wait does not itself promise idle-chat wakeup.

Local CI-watch connection failures and interruptions can include `details.transport`: a bounded phase (`not_started`, `connecting`, `tls_handshake`, `sending_request`, `awaiting_response` or `response_started`), total read/reconnect elapsed milliseconds, the wait requested at the client read boundary (after any host/setup adjustment), the final attempt’s effective wait and attempt count. These are local transport observations, not server or GitHub progress. `response_started` means at least one response byte arrived; it does not establish complete headers, a status code or a valid CI result. The diagnostic contains no addresses, headers, credentials or raw errors. It changes neither stable error codes nor retry and deadline behavior. Server refusals and successful responses retain their existing shapes.

After a temporary connection or gateway failure, or explicit service shutdown, positive CLI/MCP waits reconnect only when every target supplies an explicit base SHA, using the same pins within the original [result-wait budget](agent-client.md#quiet-asynchronous-waiting). This repeats only the read-only watch, never a review request. A batch with any implicit base does not reconnect: that base was pinned inside the lost server subscription and cannot safely be recovered by a new call. Verify the original comparison and supply explicit base pins before starting another bounded wait. If recovery cannot complete, the diagnostic retains the pins and safe reason. The interruption does not establish failed GitHub CI. A `ci_watch_response_limit` refusal asks the caller to watch fewer targets per call, preserving the original comparison pins. Other refused CI waits retain a safe reason identifying the boundary: `ci_watch_scope_read`, `ci_watch_binding_read`, `ci_watch_capacity`, `ci_watch_observer_unavailable` or `ci_watch_canceled`. These distinguish local reads, subscription capacity, observer availability and request cancellation; they do not establish a SQLite cause, provider failure or deployment. Only the bounded transport failures and explicit shutdown covered by the client wait contract reconnect; other refusals retain their source pins and request ID without broad automatic retry. The service separately absorbs refused local read admission within its existing wait budget.

The API is `POST /api/v1/projects/{project_id}/reviews/ci/watch` with body `{"targets":[{"pull_number":42,"head_sha":"FULL_HEAD_SHA"}]}` and optional `Prefer: wait=N`. For a PR-only request use `{"pull_number":42,"resolve_head":true}`; requesting resolution with explicit head or base pins is invalid. Current wait clients send `X-FC-CI-Watch: change-v3` for passed and failed baselines and the exact optional `merge_base_mismatch` identities introduced by `change-v2`. Existing `change-v1` and `change-v2` callers retain failure/attention-only baselines: an unchanged pass still wakes them. Version `1` keeps its earlier mismatch response shape. Request targets use the existing `after_observation_key` and `failure_workflow_ids`; passed rearming adds no JSON field or user flag. Despite using POST for the bounded target list, this requires project read access and has no idempotency key or durable mutation. PRs need not be enrolled in the Delivery queue. The project must have a configured GitHub observation capability. A watch never requests reviews, spends review allowance, reruns CI or changes branches, jobs, notes or queue membership.

Deploy support for `change-v3` before installing clients that request it. A new-client/older-server pairing that cannot honor the requested capability fails with an explicit unsupported-capability refusal; the client does not silently fall back to failure-only behavior or polling. Already-running MCP sessions retain their loaded client and schemas until a host-supported reconnect; they are not forcibly restarted. An installed current bound CLI can use the new behavior without changing that MCP session. Verify the executable actually running through the [client release guidance](agent-client.md#profiles-and-identity).

Overlapping watches share the existing observation workers and provider-account limits. A new subscriber requires a collection started after its registration, without withholding an already fresh verdict from another subscriber. A subscriber that returns or cancels leaves no freshness demand behind. An in-flight collection stops when no remaining subscriber, CI hint or due fallback check needs it, without replacing previously completed observations. Actual CI hints still request shared fresh proof. SHA-only CI hints received during a collection are reconciled with its selected CI commit before publishing the verdict. This holds at most thirty-two distinct unmatched commit hints per active collection; overflow conservatively requires a refresh, and completion or cancellation releases those hints. Signed [GitHub webhooks](github-observation.md) prompt observation, with five-second event coalescing; an active-only sixty-second fallback recovers missed events. These are scheduling intervals, not completion deadlines: provider time, account backoff and worker capacity still apply. No per-wait provider polling loop is started. Subscriptions are process-local and bounded; a service restart ends the HTTP subscription, while a capable client's original positive wait can reconnect when every base pin is explicit. A replacement observer never supplies results for a subscription owned by its stopped predecessor.

Selected workflows receive their latest-run attempt reads before older skipped-run history uses the remaining shared budget. Required attempts are reused; optional failures stop fanout and retain normal account backoff. This changes neither the forty-second provider budget nor the thirty-two-attempt bound.

A single-target CLI wait asks for best-effort failed test names when the required gate fails. For up to three uniquely identified current failed Actions jobs, `failed_job_tests` binds each failed check to its workflow, run, numbered attempt and job, and names the required gate check in that same attempt. This also covers failures behind a required aggregate job without assuming a dependency graph. It returns at most eight recognized Go or JVM test identifiers per job, never raw logs, signed links or other provider text. `failure_detail_state: unavailable` means names were not proven or available within the existing wait; the failed gate remains authoritative. For any failed target, MCP `wait_for_ci` and the CLI also add each failed job’s `name` and `url` (its GitHub Actions job page) to those rows, opting in with `X-FC-CI-Failed-Jobs: 1` so strict older clients never receive the fields. Failed job links can name repositories such as `.github`. The GitHub Actions URL must match both the run ID and the job ID. MCP also asks for test names on a single-target wait. Batch and legacy calls do not request log reads. Clients discard malformed or unsolicited test details while keeping a valid failure verdict. A malformed detail state invalidates its optional rows too. Duplicate fields, malformed required checks and invalid workflow observations still invalidate the response. Collection stops at 3 seconds total and at 1 MiB per job, with no additional scopes, configurable redirect hosts, or persistent copies.

## Optional exact job start

Use `--main-job PR:WORKFLOW_ID:EXACT_NAME` (quote names containing spaces). It
adds exact run and job progress to the usual terminal wait; add
`--return-on-start PR` to end that wait when it observes the named job in
`running` state. If the job starts and completes between observations,
`completed` alone does not satisfy this option; the wait can stay pending while
required CI is unsettled. For example:

```sh
fc reviews ci-wait --target 42:FULL_HEAD_SHA:FULL_BASE_SHA \
  --main-job '42:123456:Required Smoke' --return-on-start 42
```

MCP/API: send `main_job: {workflow_id, name, return_on_start}` on the target.
API requests require `X-FC-CI-Watch: change-v3` and
`X-FC-CI-Workflow-Details: 4`. A `started` result leaves the target pending; this
is not a required-CI pass and does not authorize a merge. The optional result field
`main_job.pr_attribution` is `exact_pr_comparison` only when both Actions
inventory reads link the selected run and attempt to the pinned PR head and
base; `unproven` means the job is informational without that linkage. Neither
value proves the tested merge commit or gives required-CI credit. Required terminal
outcomes and selected failed-workflow attention take precedence. To wait for
the verdict, use the original comparison pins and omit return-on-start.

`main_job.run_url` links to the observed Actions run. `queued` means the run
is queued; `waiting_for_runner` means the exact named job reports queued,
not that a runner shortage or start time was verified. `running` and
`completed` describe that exact job, not the required gate. `not_observed`
means the run is known but no exact job status was proven. Missing detail
does not prove that no run exists.

## Durable named-job success notice

This is separate from the temporary CI wait and is **on by default**. When a
CLI `reviews ci-wait --main-job PR:ID:NAME --return-on-start PR` returns because
that exact job is running, the CLI enrolls a success notice for the calling
worker: the Controller sends that worker one notice when the job succeeds, so
the worker can stop waiting. A failed job sends no notice. The target's
`success_notice` reports `enrolled` with the watch ID and expiry, or
`unavailable` with a reason; the CI result itself is unchanged. Pass
`--no-success-notice` to skip it. MCP `wait_for_ci` does not enroll, because
OAuth connectors cannot.

Missing read permission or an ambiguous attempt prevents proof. Enrollment
and each success collection require repository and required-check authority
to agree between the two snapshots in that collection. The watch pins the
named job's identity and comparison, not the enrollment-time required-check
policy, so a policy change between collections does not by itself invalidate
later stable proof of the same job.

Unlike the informational job progress above, durable enrollment requires a
verified comparison and at least one required check in the default-branch
gate. The selected job does not itself have to be a required check. A gate
with no required checks cannot produce enrollment proof; this does not mean
the job is not running.

The reader is the project's selected capability credential. With no operator
setting, the first enrollment reads that credential's GitHub account and uses
it only when it is a **user** account; any other credential leaves the notice
unavailable. An operator may still pin `named_ci_watch_reader_account_id` in
the private review-adapter catalog; a pinned reader never adopts another
account. A mismatched reader or disabled provider does not fall back to any
other adapter. The project must have active review configuration.

Request `POST /api/v1/projects/{project_id}/reviews/ci/named-watch` via the
native API as the existing selected static connector worker with write
permission, with `X-FC-Worker`, the current instance header where required
by the native client, and an `Idempotency-Key`. The request must explicitly
consent with `notify_on_success: true`. Example body (use real comparison
SHAs in place of the placeholders):

```json
{"notify_on_success":true,"pull_number":42,"head_sha":"FULL_HEAD_SHA","base_sha":"FULL_BASE_SHA",
 "workflow_id":123456,"job_name":"Required Smoke","ttl_seconds":3600}
```

Choose a TTL from 300 to 86,400 seconds. Enrollment returns a watch ID and
expiry only after the exact current pull-request attempt and named job
are independently proven running. GitHub records a `pull_request` run and
its check runs on the PR head, not on the test merge it checks out, so the
watch proves the named job on that exact head while the PR keeps the same
head, base and verified test merge. It does not claim which merge commit the
run tested; merge coverage stays with the required gate. Exact retries keep the same
receipt and do not extend expiry. MCP `wait_for_ci` and CLI waits without
`--return-on-start` do not enroll.
Admin-only, browser, OAuth, paused or retired worker access is not supported.

New enrollment also needs enough lifetime for a full serial sweep of the
unsettled watches, without taking capacity reserved by an earlier expiry. The
instance admits at most 64 unsettled watches and budgets 120 seconds per watch
(the 30-second pause between passes, up to 45 seconds for an already-admitted
enrollment to release the reader permit, up to 40 seconds of the sweep's
provider work and 5 seconds of local overhead). A short TTL or an earlier
existing expiry can therefore return `429 overloaded` below the count limit.
This reserves nominal scheduling capacity, not a wall-clock guarantee during
provider cooldown, outages or controller downtime. A scheduled provider read
honors a proven service-unavailable retry floor on the instance's shared named
reader cooldown, not a separate cooldown for each GitHub reader account. A
response without proven timing adds no such floor. Expiry sends no notice.
Enrollment and success also require GitHub's explicit association of the run
with this PR's exact head and base.

Replacing a connector does not transfer its existing watch or release its
reservation immediately. An equivalent enrollment for the same worker can
return `409 conflict` until the original watch expires, even if the old
connector is no longer eligible for success notices. Use the ordinary read-only CI wait
for current status in the meantime; it does not replace the durable notice.

The one bounded instance-local supervisor can resume eligible work after
a daemon restart on the same instance. It rechecks the original connector
and reader, and that the project is not paused, and never follows a changed comparison or rerun.
Pausing the worker invalidates existing watches; resuming does not re-enroll them.
The successful exact named job, not the required-CI verdict or merge
permission, triggers one Controller-origin notice to the enrolling worker.
Failed, unproven, expired, or replaced-instance watches do not send success.
