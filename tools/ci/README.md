# CI selection

`go-tests.py` assigns the output of `go list ./...` to twelve duration-balanced race shards. It uses the same deterministic longest-first packing rule as the develop planner. The four packages previously partitioned on main can split into recorded top-level names and one remainder. Other packages run whole. The remainder owns every unrecorded test, example, or fuzz seed, including names added after the timing inventory was generated. A Go run name stays together with its subtests and any identically named internal and external implementations. Timing weights affect placement only.

Each shard runs at most one race process at a time. Backup package invocations retain the existing thirty-minute headroom and other packages retain the twenty-minute deadline. `python3 tools/ci/go-tests.py plan --shard 0` prints the planned calls without executing any tests.

The current weights come from the twelve successful race jobs in [main CI run 49434614465, attempt 1](https://github.com/FireController-FireDevOps/FireController/actions/runs/49434614465/attempts/1). Refresh them with the twelve elapsed-event files from a single verified successful full main attempt. Extract the files to one directory and run `python3 tools/ci/go-tests.py record DIR --run-id RUN_ID`. Names without an individual timing use their family's median nonzero weight. Timing upload is optional for an individual CI result. The plan and its estimates do not establish Hosted wall time.

`development-checks.py` (the `changes` job) compares a candidate against the exact source of a successful CI run: for a push, the latest successful push run on the same branch; for a pull request, its base commit, only when a push run already succeeded for exactly that commit. Documentation-only changes (added or modified Markdown at the root or under `docs/`, plus the PR and issue templates) skip race, packaged qualification and native smoke; source/browser and documentation checks still run and `validate` accepts only those three skipped families. Markdown that code embeds or reads (`CODE_READ_DOCS`; a repository scan in `test_development_checks.py` flags relative reads, joins, embeds and `docs` folder listings that are missing from it), anything under `skills/`, any deletion or rename, and missing or unavailable comparisons prevent the docs-only shortcut.

The local batch gate starts each top-level Make target without inherited Make options or extra makefiles. The checked-out Makefile sets the race base, slow-test threshold, package and test selection, shards and test timeout. Local worker and scratch-space settings still apply. For a hosted rerun, the gate can carry earlier successful jobs forward only when the history accounts for every attempt. The current attempt must pass `validate`.

## Go race scope

Protected branch pushes and pull requests into `main` or `develop` run full qualification. Pushes to `claude/batch-test-*` also receive full qualification of their exact release candidate; this workflow does not publish artifacts for deployment. Same-repository pull requests behind the front, with an unprotected base, use light CI and do not delegate proof to a deepest descendant. Forks still use full mode.

Light stack mode runs source/browser, packaged qualification, the independent container runtime check, and Windows checks. It skips Go race and macOS. No changed-package planning is required to decide this mode. A retarget into a protected base never inherits a light result. Every substantive run, including one reusing qualified heavy jobs for the exact comparison, must pass the fresh container check. It builds the image and verifies its non-root UID/GID, Git and HTTPS dependencies, and temporary bare repository creation with no network, a read-only root filesystem and dropped capabilities. This is not deployment or external provider qualification.

A same-repository stack comparison can reuse an already successful direct attempt-one macOS job for the same immutable PR and merge SHA. When the exact predecessor also passed `stack-validate`, all twelve race shards and every ordinary job in the branch’s full graph, later duplicates can reuse the heavy jobs while running fresh source/browser and `stack-validate`. The selector checks the exact predecessor’s proof artifact and successful producing step. Missing, expired, conflicting, changed or in-flight proof leaves the normal jobs in place. A new direct full run publishes proof only after passing the full graph; a reuse result cannot seed a reuse chain. A failed macOS job supplies no reuse evidence. GitHub may preserve completed jobs on an exact failed-jobs-only rerun.

The selector and gate classify `main` and `develop` case-insensitively, like Actions check naming. Git ref and comparison identity still use the exact spelling. Protected targets use the check named `validate`. Every stack comparison, light or full, uses `stack-validate`. GitHub attaches the check to the PR head, so a check on a stack base must never carry the protected requirement's name. After a base-only retarget into a protected branch, synchronize the PR head to start full CI for that comparison. The stack validation job records the immutable comparison in an Actions step for the [FireController CI watch](../../docs/ci-wait.md). A controller without support for that proof will continue waiting for `validate`.

Each CI job checks out the immutable event SHA, even on partial reruns. The PR merge commit must have exactly two parents, the recorded base followed by the recorded head. Rerunning an event preserves that comparison. An unavailable original checkout fails closed. For a promotion or retarget, use a fresh event that carries the new comparison.

Local `make check`, `make test`, build and smoke entry points retain their existing coverage. `make test-race` uses duration-balanced concurrent worker slots (`GO_TEST_JOBS`, default the CPU count up to eight). CI still uses one race process per shard. The local lighter `make check-predeploy` runs the changed packages with race instrumentation except their recorded slow tests, and the remaining tests without race instrumentation, then the ordinary budget tests and vet. The two functional test commands inside local `make test-predeploy` use cached test results and retry eligible named failing tests once, reporting a pass on retry as flaky; these are local iterations only, not substitutes for mandatory fresh CI or the exact ordinary budget checks. `make test-changed` instead runs one ordinary Go test invocation (with Go's default result caching), without the runner's retry-to-pass behavior. Retries require an explicit pass for the selected test, its failed subtests and its package. Packages whose test sources mention `TestMain` are excluded because a custom exit can be invisible in Go’s JSON output. CI refuses both retry-to-pass and test result caching. `GO_TEST_PACKAGES` and `GO_TEST_RUN` select an explicit race/vet slice; their defaults include all packages and tests. The ordinary local race entry point keeps its existing twenty-minute default per-package deadline. For a local iteration, `make test-changed` runs plain tests for the packages changed since `RACE_BASE` (default `origin/main`), including uncommitted work and transitive importers through code and test imports. Changes outside a known package select all packages. On Linux, `make test-changed GO_TEST_TMPFS=1` can use a private directory on `/dev/shm` for a focused run when it permits binaries to execute and at least 1.5 GiB is free. Disk is the default. Go removes its build scratch space and the runner removes the private directory on exit. Full-package fallback and CI use the normal temporary directory. [Development](../../docs/development.md#build-and-checks) owns commands and qualification boundaries. Selection performs no provider work and grants no publication or deployment authority.

The [CI scheduling contract](scheduling.md) owns this workflow's job inventory and per-PR and per-branch supersession.

The predeploy split compares parsed declarations in the files Go selects
for each build. When the same name selects different implementations, both
builds run that name, even if that repeats a shared test.

## Full CI for the first PRs of a stack

The front PR always runs full. A stack PR runs light, and `validate`'s job posts a `Full CI` commit status on its head: pending, linked to the run and naming the test merge. When the PR's reviews close and it is among the first `settings.review.full_ci_stack_depth` PRs of its stack, FireController adds the `full-ci` label and [reruns that run](https://github.com/FireController-FireDevOps/FireController/blob/develop/docs/review-source.md#full-ci-on-review-close). The selector reads the label live, because a rerun repeats the labels its event first carried, and runs all twelve race shards and both native platforms. The status then turns to success or failure, and FireController takes the label off.

A full stack run reports `stack-validate` like a light one. The PR still needs `validate` on its own comparison once it reaches the front. Every same-repository PR run with a full verdict posts the status, so a PR that moves to the front replaces its old pending one. Failed quick checks post nothing. If GitHub refuses the label read, the run stays light; if it refuses the status, the run only warns. The PR's own merge commit supplies the workflow, so a PR follows this rule once its base and head carry it. The settings are `settings.review.full_ci_workflow` `ci.yml`, `settings.review.full_ci_label` `full-ci` and `settings.review.full_ci_status` `Full CI`.

## Full qualification after a stack topology change

A PR moving to the front must synchronize its head, then pass full CI on the exact protected comparison. An earlier stacked check or a rerun of the old event never qualifies the new comparison.

## Rerun CI on base change

A pull request's CI runs on `opened`, `synchronize`, `reopened` and `ready_for_review`. Changing only its base branch does not start CI for the new comparison. Required checks from the original base remain stale; both a full rerun and a partial rerun preserve the old event SHA. To validate the new base, synchronize the pull request head and check that the resulting run uses the expected comparison.

The same-repository [base change notice](../../.github/workflows/base-change.yml) calls the [legacy reusable path](../../.github/workflows/rerun-ci-on-base-change.yml) on actual base retargets, not title or body edits. The helper reads the current PR, exits if the event has been superseded or the same branch was only re-set, and explains when fresh CI is needed. It never cancels, reruns or dispatches CI. Existing callers can keep their `workflow` input while migrating, but it no longer selects anything. Forks continue to use ordinary PR synchronization.

## Native smoke runner retry

When GitHub cancels a native smoke job because no hosted runner was available, the [retry workflow](../../.github/workflows/native-smoke-retry.yml) can rerun failed jobs twice while the commit remains current. Other failures still need investigation. The required check stays `validate`.

## Machine lock

Concurrent local verification runs can starve deadline-bound tests. The heavy local entry points, including `make check`, `make check-predeploy`, Go test runner invocations other than `changed`, runtime budgets and packaged smoke, take the user-wide `${XDG_CACHE_HOME:-~/.cache}/firecontroller/heavy-work.lock` before its normal checks. It waits without changing test timeouts. Run `python3 tools/ci/machine_lock.py status` to see the owner. Nested steps under the verified holder reuse the lock. The kernel releases it on exit. Hosted CI and direct focused `go test` calls retain their normal scheduling. An optional `HEAVY_JOB_RUNNER` command can coordinate with other projects on this machine; it runs before the existing machine lock and is not a replacement for it. No command is configured by this repository.

A `HEAVY_JOB_RUNNER` wrapper must pass the child’s stdin and stdout through unchanged and write its own messages to stderr. The lock holder waits for the child’s exact `ready` line on stdout. Extra output before that line fails admission.

`make test-changed` calls Go directly without the machine lock or process-group supervision. Schedule it separately from heavy checks.

The machine lock, supervised Go runner modes and source-failure wrapper start owned commands in their own process groups. One owner observes the leader without reaping it, including during the readiness handshake. On failure or cancellation it stops the group before reaping. On both normal exit and cancellation it drains the owned session before releasing the lock. This includes fixtures that change process groups with `Setpgid`. Commands that create a new session need their own supervisor. When the local Go runner holds the lock directly, a watchdog for each build, test and retry holds a copy of the lock until cleanup finishes, even if the runner is killed. The workload does not inherit the lock descriptor. Nested Make and Go jobs stay in their existing owner’s group. A pinned deploy phase owns its own group for cleanup between phases. When another process holds the machine lock, a watchdog stops that group if its supervisor dies. The supervisor signals the watchdog and waits for it to drain the session before stopping the group. The holder waits for the watchdog before releasing the lock. Repeated cancellation signals cannot cut this wait short. The command reports the first signal.

## Python suite coverage

`make ci-selection-check` runs `test-coverage.py` once. Each directory in
`SUITES` runs in a fresh interpreter. Deployment tests keep the symlinked
temporary directory. A successful run must account for every tracked
`test_*.py` by a completed, non-skipped test from that file or a reason in
`test-coverage-skips.txt`. Remove obsolete skips. The workflow checks the
step output separately so a skipped Make recipe cannot count as a pass.

## Optional pre-push format check

`make hooks` installs the repository's pre-push hook through `core.hooksPath` in this clone. Its changed-file Go, browser and Markdown format checks do not replace full source checks. The hook checks the committed files being sent, and refuses to validate changed files that differ from the commit in the checkout or index. `make pre-push-check BASE=ref` runs the formatting check directly, including local changes to tracked files. Stage new files first. Whole-tree documentation link checking remains in `make docs-check`.
