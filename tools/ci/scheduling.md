# Shared CI scheduling

GitHub groups ordinary CI by event and full ref. A newer source event replaces ordinary queued or running CI for the same PR. Ready-for-review events have a separate group so a draft promotion can qualify the exact revision without cancelling an in-flight ordinary check. Pushes to each branch have their own group. Each admitted push finishes and a newer push replaces any pending push to that branch. Every check starts after the selector and uses the immutable event commit. A PR retarget needs a fresh source event to test the new comparison.

## Concurrency

Jobs share no repository-wide lanes. Runs for different PRs and push branches proceed at once, and every job of a run starts as soon as its prerequisites finish. GitHub's account-wide hosted runner limit is the only cap, and it admits queued jobs first come, first served. The one job-level group is publication: `container-publication-${{ github.ref }}` with `queue: max` and no cancellation, so two publishers of the same ref never overlap and none is dropped. [GitHub concurrency guidance](https://docs.github.com/en/actions/how-tos/write-workflows/choose-when-workflows-run/control-workflow-concurrency)

A failed source check stops the long steps of its own run early without cancelling it. The race shards and the main packaged qualification steps run under [`unless-source-failed.py`](unless-source-failed.py), which polls the run's jobs every 30 seconds and fails its step once `Source and browser checks` has failed. The run then ends failed, not cancelled, so the branch CI alert and deploys see a red branch. An admitted `main` push still runs to completion. Provider errors never stop a step.

The ordinary group is `firecontroller-ci-${{ github.event_name }}-${{ github.ref }}` and a ready event appends `-ready`. Until 12 December 2026, newer pushes also cancelled the running push. Twelve develop runs in a row were cancelled when pushes arrived every 10 to 15 minutes and runs took about 25 minutes. The current groups start work immediately.

From 7 November to 12 December 2026 every job held one of twenty fixed lanes (`firecontroller-ci-slot-0` to `-19`), capping this repository at twenty concurrent jobs. Fixed assignment made a job wait for the same lane in another run while runners sat free: in the 24 hours to 12 December, 291 of 1,280 queued job-hours waited on a busy lane while the account was below its limit. The cap was removed, leaving FireController and other repositories sharing the account limit in arrival order.

A full PR run has nineteen jobs and a full branch push has twenty. Each race shard runs one test process at a time to preserve the two-second request deadlines exercised by the race tests. Eligible middle PRs and verified stack drafts run the light checks and Windows smoke, without race or macOS. An exact completed duplicate reruns the selector, static checks and `validate` after verifying the prior heavy results. A qualified website-only `develop` push uses eighteen jobs. A qualified documentation-only run uses three jobs, or fifteen on a `develop` push or a PR into `main`. Publication waits for successful validation and only pushes to selected branches can publish revision-tagged artifacts. The protected `validate` check keeps its name and blocks failed or cancelled required families. [Race, native and exact reuse rules](README.md#go-race-scope)

Reduced stack comparisons report `stack-validate`. This keeps a reduced result on a PR head from satisfying protected branch rules after a retarget.

Race shards have a 45-minute job timeout, so a stuck shard (a hung test under the 20-minute per-call timeout, repeated) cannot hold a runner for hours.

## Local verification

`make ci-selection-check` checks the actual job inventory, the workflow supersession group, the absence of shared lanes, the publication lock and the validation gate. The model exercises same-ref replacement, independent PR and push runs and each DAG shape. It does not measure GitHub dispatch, runner availability or cancellation timing. The pinned actionlint version predates the job-level `queue` field. The workflow check ignores only that exact diagnostic and the CI-selection checks verify the queue declaration.
