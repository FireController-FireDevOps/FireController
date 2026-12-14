# CI selection

`go-tests.py` assigns the output of `go list ./...` to twelve duration-balanced race shards. It uses the same deterministic longest-first packing rule as the develop planner. The four packages previously partitioned on main can split into recorded top-level names and one remainder. Other packages run whole. The remainder owns every unrecorded test, example, or fuzz seed, including names added after the timing inventory was generated. A Go run name stays together with its subtests and any identically named internal and external implementations. Timing weights affect placement only.

Each shard runs at most one race process at a time. Backup package invocations retain the existing thirty-minute headroom and other packages retain the twenty-minute deadline. `python3 tools/ci/go-tests.py plan --shard 0` prints the planned calls without executing any tests.

The initial main weights are estimates based on the observed race-step family totals from [runs 48474149275](https://github.com/benhook1013/FireController/actions/runs/48474149275) and [48454394478](https://github.com/benhook1013/FireController/actions/runs/48454394478). The seed records the exact race-discovered main inventory revision and the develop per-case weight source used to distribute each total. Names without an individual timing use their family's median nonzero weight. The current weights come from the twelve successful race jobs in [main CI run 48959776580, attempt 1](https://github.com/FireController-FireDevOps/FireController/actions/runs/48959776580/attempts/1). Refresh them with the twelve elapsed-event files from a single verified successful full main attempt. Extract the files to one directory and run `python3 tools/ci/go-tests.py record DIR --run-id RUN_ID`. Timing upload is optional for an individual CI result. The plan and its estimates do not establish Hosted wall time.

`development-checks.py` (the `changes` job) compares a candidate against the exact source of a successful CI run: for a push, the latest successful push run on the same branch; for a pull request, its base commit, only when a push run already succeeded for exactly that commit. Documentation-only changes (added or modified Markdown at the root or under `docs/`, plus the PR and issue templates) skip race, packaged qualification and native smoke; source/browser and documentation checks still run and `validate` accepts only those three skipped families. Markdown that code embeds or reads (`CODE_READ_DOCS`; a repository scan in `test_development_checks.py` flags relative reads, joins, embeds and `docs` folder listings that are missing from it), anything under `skills/`, any deletion or rename, and missing or unavailable comparisons prevent the docs-only shortcut.

For a same-repository PR into a branch other than `main` or `develop`, the selector can also narrow Go race jobs when the base SHA already passed all twelve race shards in one successful `main` or `develop` push attempt. The tested checkout must have the exact event base and PR head as its two parents. Changes map to Linux race packages in both trees, including active test and embedded files. The plan takes the transitive reverse closure of ordinary, internal test and external test imports in both trees. Unmapped changes, shared CI or build input, ambiguous revisions, missing Actions proof, or selector failures use the full matrix. Source and browser checks, packaged qualification and both native smoke jobs run as usual. PRs into either protected branch and branch pushes retain the full matrix for code changes. Scoped jobs do not publish full-suite timing artifacts.

Local `make check`, `make test`, build and smoke entry points retain their existing coverage. `GO_TEST_PACKAGES` and `GO_TEST_RUN` select an explicit race/vet slice; their defaults include all packages and tests. The ordinary local race entry point keeps its existing twenty-minute default per-package deadline. For a local iteration, `make test-changed` runs plain tests for the packages changed since `RACE_BASE` (default `origin/main`), including uncommitted work and transitive importers through code and test imports. Changes outside a known package select all packages. On Linux, `make test-changed GO_TEST_TMPFS=1` can use a private directory on `/dev/shm` for a focused run when it permits binaries to execute and at least 1.5 GiB is free. Go removes its build scratch space and the runner removes the private directory on exit. Full-package fallback and CI use the normal temporary directory. [Development](../../docs/development.md#build-and-checks) owns commands and qualification boundaries. Selection performs no provider work and grants no publication or deployment authority.

Every CI checkout is pinned to the immutable event SHA. The PR merge commit must have exactly the recorded base and head as its two parents. Full and partial retries keep that comparison; a rebased or retargeted comparison needs a fresh PR event, such as a head synchronization. An unavailable original checkout is a failed retry, not permission to substitute the latest merge ref.

The [CI scheduling contract](scheduling.md) owns this workflow's job inventory and per-PR and per-branch supersession.

## Rerun CI on base change

A pull request's CI runs on `opened`, `synchronize` and `reopened`, so changing only its base branch leaves the required checks testing the old base. The controller reports such results as stale (CI from another base), report-only. [`rerun-ci-on-base-change.yml`](../../.github/workflows/rerun-ci-on-base-change.yml) is a reusable workflow that reruns the pull request's latest CI run after a base change: it waits until GitHub has rebuilt `refs/pull/N/merge` on the new base (up to 3 minutes), cancels a run still in progress, and reruns it, so the same required check names update on the PR head. It does nothing when the PR moved again, conflicts with the new base (the next push runs CI), or has no CI run yet. FireController calls it from [`base-change.yml`](../../.github/workflows/base-change.yml).

Another repository adopts it with a caller workflow and one change to its CI:

```yaml
name: Base change
on:
  pull_request:
    types: [edited]
permissions: {}
jobs:
  rerun-ci:
    if: github.event.changes.base != null
    uses: FireController-FireDevOps/FireController/.github/workflows/rerun-ci-on-base-change.yml@develop
    permissions:
      actions: write
      contents: read
      pull-requests: read
    with:
      workflow: ci.yml # the CI workflow file whose run is rerun
```

- The job-level `if` skips title and body edits before a runner starts, so they cost nothing and never create or replace a required check.
- A rerun reuses the original event, whose `GITHUB_SHA` is the old merge commit. The CI must check out the live merge on reruns, for example with `ref: ${{ github.event_name == 'pull_request' && github.run_attempt != '1' && format('refs/pull/{0}/merge', github.event.pull_request.number) || '' }}` on every `actions/checkout`, and must not trust `github.event.pull_request.base.sha` on a rerun (FireController selects full checks then).
- Pull requests from forks get a read-only token, so the rerun call fails for them; push to the fork instead.

Cost: one full CI run per base change (about 13 minutes of `check` wall time on FireController, the same as a push) plus a job of under a minute that mostly waits for the merge ref; title and body edits cost nothing.

## Machine lock

Concurrent local verification runs can starve deadline-bound tests. `make check` takes the user-wide `${XDG_CACHE_HOME:-~/.cache}/firecontroller/heavy-work.lock` before its normal checks. It waits without changing test timeouts. Run `python3 tools/ci/machine_lock.py status` to see the owner. The kernel releases the lock on exit. Hosted CI and focused `go test` calls retain their normal scheduling.
