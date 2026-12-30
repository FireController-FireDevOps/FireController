# Development

| When | What to run |
| --- | --- |
| While working | Run the focused tests for your change. Use `make check` for the complete local checks. |
| Before pushing | Run `make hooks` once per clone. Run `make test-changed` before pushing. |
| Before deploying | Run `make batch-gate` on the exact candidate and check the `develop` push. Follow [How to deploy](releases.md#how-to-deploy). |

For command help, profiles, reads and writes see the [agent and client contract](agent-client.md#cli-behavior).

## Build and checks

Use Go 1.27, Node.js 22.22 or newer, Make and a C compiler such as `gcc` on Linux/WSL. `make check` also requires Python 3.9 or newer, `jq` for the GitHub Actions notice test, and cgo enabled for race tests; CGO-free `make build` needs no C compiler:

```sh
npm ci --ignore-scripts --no-audit --no-fund
npm --prefix webapp ci --ignore-scripts --no-audit --no-fund
make check build
make smoke
./bin/fc version
./bin/fcd --data-dir /private/firecontroller --listen 127.0.0.1:8080
```

`make check` validates the workflow and CI selection, type-checks the browser, runs its focused API/SSE tests, verifies Go formatting, runs fresh Go tests with the race detector as duration-balanced slices on every core (at most eight processes, `GO_TEST_JOBS` overrides) with an explicit twenty-minute per-call timeout, separately runs the named runtime-budget and scale proofs without race instrumentation, runs `go vet`, and checks documentation and source converters. `make test` remains the complete local Go entry point: `test-race`, `test-budgets` and `vet`. `GO_TEST_PACKAGES` selects packages and `GO_TEST_RUN` defaults to `.` for race-test selection. Runtime budgets keep their existing deadlines and always run without result caching.

`make check-predeploy` is the lighter local version in `make batch-gate-local`, for an urgent deploy that can't wait for CI: race on packages changed since `RACE_BASE` (default `origin/develop`, including uncommitted work) except their slow tests, every other Go test without race instrumentation, then the runtime budgets and vet, alongside the same source, browser and documentation checks. Its Go tests use the result cache between local reruns. A failed test is retried once; one that then passes is reported as flaky rather than failing the check.

Same-repository PRs in the middle of a stack run light checks without race or macOS. A code PR from this repository into `main` runs light while reviews are open and needs full race after they close. See [Go race scope](../tools/ci/README.md#go-race-scope). `make test-changed` is the worker check before a push: changed packages plus the packages that import them (see [CI selection](../tools/ci/README.md)).

CI runs on `develop` and `main` pushes as well as pull requests. Pushing a release candidate's exact commit to a `claude/batch-test-*` branch gives it the full run before `develop` gets it, macOS included, and nothing is published from there. Every admitted push run finishes; a newer push only replaces the pending one, and a deploy takes the newest `develop` commit whose push run and batch gate (`make batch-gate`) both passed. The gate runs no tests of its own: it passes, and records the commit on this machine, when every job of the newest `claude/batch-test-*` run is green for exactly that commit. A Mac job that no machine has taken doesn't hold it up and is named in the output; a Mac job that failed stops it. A `develop` push runs no macOS smoke, because hosted Macs are scarce and often never start; PRs into `main` and `main` pushes still run it. A deploy needs a fully successful `develop` push run. After validation, trusted pushes publish the tested container and matching client bundles through the [release path](releases.md).

CI exposes quick source/browser checks independently from packaged qualification, container-runtime checks and native Windows/macOS smoke (Windows only on `develop` pushes). None waits for the Go race suite before starting.

Packaged qualification uses an explicit Ubuntu 24.04 image so rolling hosted-image changes do not silently replace its browser dependency baseline. It builds the actual browser/binaries, verifies embedded assets, runs each named runtime-budget and scale proof once, exercises packaged/migration/browser smoke and preserves the standalone macOS cross-build check (Windows smoke builds the Windows binaries natively; a website-only `develop` push, which skips native smoke, cross-builds them here instead). The source/browser job builds and tests the embedded browser and verifies that generation leaves the tracked asset directory unchanged. The required `validate` check runs even after failure and requires every job family to succeed, except for the website-only and documentation-only omissions described in the release contract. Every main-bound PR and every develop push requires the full race matrix. Other skipped or cancelled families cannot pass it.

Run `make ci-selection-check` on Linux or WSL. Its deploy tests depend on Linux `/proc` interfaces, so this target is not supported on native macOS.

`make test` excludes only the exact [ORDINARY_BUDGET_TESTS](../Makefile) names from race runs. For each selected owner, `make test-budgets` requires fresh discovery and execution with `-race=false -v -count=1 -timeout=20m`, even with a `GO_TEST_RUN` filter. Discovery failures fail the target. The maximum HTTP review transfer and other full-size checks keep their real deadlines and assertions. `BACKFILL_REAL_SIZE_TEST` runs at full size here and with a smaller history under race. Smaller functional and corruption checks retain race coverage.

`make offsite-smoke RCLONE=/absolute/path/to/rclone` exercises the built `fcd` operator commands against disposable loopback S3, including crypt encryption, retention, failed authentication, corruption and source-independent inactive restore. It also checks that the weekly restore proof stops a real rclone download before clearing its scratch. It requires an installed rclone but no real cloud credentials. CI pins and checksum-verifies rclone before running this qualification; ordinary Go tests do not start external tools. See the [offsite guide](offsite-backups.md) for an independent local MinIO fixture and the separate real-provider proof boundary.

The full Go race matrix runs twelve shards. [CI selection](../tools/ci/README.md) packs packages and the top-level tests of long packages into shards by recorded duration, and each shard runs one test process at a time, because concurrent race processes on a hosted runner push request-deadline tests past their budgets. Locally the same tests can miss deadlines when the machine is loaded; lower `GO_TEST_JOBS` if that happens, and CI remains the authority. Every recorded and new test in a selected package runs exactly once, and subtests stay with their parent. Heavy fixtures open their stores through [`internal/fixturestore`](../internal/fixturestore/fixturestore.go), which builds each schema once per test process and gives every copy fresh identities; migration, bootstrap and compatibility tests keep opening fresh stores. CI supersedes older runs for the same PR or push branch; runs for different PRs and branches proceed at once. The [CI scheduling contract](../tools/ci/scheduling.md) owns the job inventory and concurrency groups. The selected runtime-budget and scale proofs run without race instrumentation in packaged qualification. Other selected tests run under race instrumentation. Each race call keeps the twenty-minute deadline, and a shard runs all its calls even after one fails.

Go module and compiled-object caching is enabled for race, qualification and native jobs, with the Go version, operating system and `go.sum` included by the pinned setup action. Race builds use a distinct `GOCACHE` path so their cached objects remain separate from ordinary builds. No test database, credential, provider capture or packaged runtime state is cached. `-count=1` forces tests to execute on every run even when compiled objects are restored. Cache misses or eviction affect speed, not coverage or pass criteria. Packaged qualification installs browser system dependencies separately from the pinned Chromium download, with ten- and five-minute setup bounds respectively. Slow Ubuntu package mirrors therefore have their own budget and failure step; browser smoke still has its independent two-minute limit.

For browser dependency setup, the disposable Ubuntu runner prefers the HTTPS Ubuntu archive over the Azure archive that stalled large package downloads in qualification. The [runner image's existing mirror-list transport](https://github.com/actions/runner-images/blob/main/images/ubuntu/scripts/build/configure-apt-sources.sh) remains in use, with Azure and Ubuntu security archives retained as fallbacks. This changes mirror priorities only; package suites, signing keys, validation and setup/test deadlines are unchanged. The selected order follows [APT's mirror-list priority semantics](https://manpages.ubuntu.com/manpages/noble/man1/apt-transport-mirror.1.html).

`make build` builds the embedded browser (generated, not committed) and produces CGO-free `fc`, `fcd` and `fcmcp` binaries. `make smoke` runs the built daemon, CLI and MCP binaries together in a private synthetic fixture, checking bootstrap, exact mutation replay, bounded stream cancellation, same-session reuse and restart. It never rebuilds the binaries; the [packaged smoke guide](../tools/packagedsmoke/README.md) owns its budgets and proof limits. The [MCP guide](mcp.md) describes its local stdio tool interface. CI also cross-compiles Windows amd64 and macOS arm64 and runs the packaged workload on native Windows/macOS runners. The required `validate` result requires every selected race shard and native job to pass. The [CI selection contract](../tools/ci/README.md#go-race-scope) defines when all twelve race shards are required. The packaged smoke guide records actual native outcomes and remaining limits; cross-compilation alone is not runtime proof. Go's `GO` and `GOFMT` Make variables can select a locally installed toolchain. The browser guide documents the generated browser build and direct Go builds without Node.

On Linux, install the Chromium revision for the pinned Playwright dependency and run `make browser-smoke` for the separate actual embedded-browser lifecycle check. The [packaged smoke guide](../tools/packagedsmoke/README.md#embedded-browser-lifecycle) owns setup, budgets and limitations. Linux CI's packaged qualification job runs `make smoke`, `make offsite-smoke` and `make browser-smoke` after building the service. Native Windows/macOS CI runs the coordination and upgrade packaged workloads; it does not run the Linux migration or browser targets.

The optional [CodeRabbit golangci-lint integration](https://docs.coderabbit.ai/tools/golangci-lint) discovers the root [`.golangci.yml`](../.golangci.yml). It retains all 28 documented assertive-profile linters and test analysis while supplying the `packaged_smoke` tag, so the packaged test package can be type-checked without executing its workloads. A repository config replaces the generated provider profile; keep that enabled set explicit. With golangci-lint 2.14.0 and the project Go toolchain, use `golangci-lint config verify` and `golangci-lint run ./tools/packagedsmoke` for focused validation. This optional lint does not replace `make check` or packaged runtime proof; local results do not establish CodeRabbit's exact sandbox invocation or platform coverage.

Explicit [browser coordination views](browser-coordination.md) read worker pause/focus and note current/history data without mutation or automatic archive expansion.

CLI `version` reports the running executable’s source revision and source state (`clean`, `modified` or `unknown`) alongside its version. `context` and `doctor` include `client_version`, `client_source_revision` and `client_source_state`. Unknown build metadata is explicit. The MCP connection reports its own running client, which may differ from a newly invoked launcher after an upgrade; reconnect the host’s existing MCP session to load the replacement. This metadata identifies the client, not the service runtime.

## Stack and develop

Stack PRs into `main` are slices of `develop`, and `develop` must contain every stack PR's head commit. The `Develop contains head` status checks exactly that with Git ancestry ([workflow](../.github/workflows/develop-contains-head.yml)): a PR head that is behind `develop` passes, and a head with any commit `develop` never received fails. When `develop` moves, the workflow checks every open PR. It skips the write if the latest status already has the same result and description. A push to a PR into `main` or a stack branch cannot start a workflow that only `develop` has, so FireController dispatches the workflow on `develop` for each new queued PR head ([integration report](review-source.md#integration-branch)). The checker always runs from `develop`. The status is required on `main`.

- **When you [roll up PRs](../skills/firecontroller-use/SKILL.md#if-you-run-the-project),** the combined head must also reach `develop`. Check that `develop` contains the new merge commit before merging the bottom PR into `main`.
- **New work** starts on `develop` and is later cut into a stack slice, which passes at once.
- **Review fixes** are committed on the stack branch that holds the reviewed code, so the fix is one commit in both places. FireController's [integration branch](review-source.md#integration-branch) setting (`develop` here) merges each stack push into `develop` within minutes; a conflict goes to the PR's review owner and the status stays red until someone merges the head into `develop` by hand. Later stack branches pick the fix up at their next restack.
- **Never rebase or force-push a stack branch.** New commits would be missing from `develop`.
- **"Contained" is not proof the content is there.** Some reconciling merges recorded a slice as merged and kept `develop`'s files. Before saying a slice is already in `develop`, and before merging `develop` into `main`, run [`tests-not-on-develop.py`](../tools/diagnostics/README.md#tests-missing-from-develop) and look at what the listed tests covered. Many were renamed or replaced on purpose; copy the doubtful ones into a scratch copy of `develop` and run them.
- **CI travels with the code.** A slice that adds code or tests also carries the Makefile and workflow lines that run them; a CI change several slices need goes in the lowest one. `tools/ci/test-coverage.py`, run by `make ci-selection-check`, runs each directory in `SUITES` and verifies that tests actually started from each tracked `test_*.py`. The workflow requires a successful completion output. A test that must not run in CI goes in [`tools/ci/test-coverage-skips.txt`](../tools/ci/test-coverage-skips.txt) with its reason. Go and browser tests run whole-tree and are not listed.

## Easy to miss

- **A new page** also needs its route in `uiRoute` in `internal/webui/webui.go`. Without it, links inside the app work but a reload or direct link returns a JSON 404.
- **A new server error code** also goes in `serverErrorCodes` in `webapp/src/api.ts`, or the browser shows a generic error.
- **A new normal wait** in review scheduling goes in `normalStopReasons` in `internal/reviewexec/held_faults.go`. Otherwise it counts as a fault, and its retries can spend reviews.
- **Anything new that is stored** needs a limit or a clean-up in the same change.
- **An index** must not use `julianday` on times with nanoseconds. SQLite versions round them differently, so another version's integrity check fails. Cut the text to milliseconds first: `julianday(substr(x,1,23))`.
- **A new Python file in `tools/deploy`** also goes in `MODULES` in `tools/install/deploy_helper_package.py`, or deploys refuse to start. Host tools that a deploy does not load live elsewhere, such as `tools/restore-proof`.
- **Stored data that changes on every start** needs excluding in `tools/packagedsmoke/upgrade_test.go`, which compares the whole database across restarts.
- **Expected "not available" answers** the website asks for should be a normal reply with a flag, not an HTTP error. The browser smoke fails on any status of 400 or above that it does not know.
- **File permission tests** expect `umask 022`. `make test-changed` sets it. In a plain `go test` with 002 or 077, some fail for no real reason.
- **Unpushed commits for `develop`** are rebased onto the newest `develop`, not merged with it. A deploy follows only first parents, so a merge can hide commits that already passed.
- **Bulk GitHub reads** (more than a few dozen calls) run one at a time and stop while a reserve of the hourly allowance is left. Agents and the server can share one GitHub login, and a drained allowance stops the server's own reads.

### Slow or refused reads

Reads that pass their time limit are refused as `overloaded`. Count database pages before timing anything, because timings vary too much on a busy machine: run the page's statements against a private full-size copy and add up `SQLITE_DBSTATUS_CACHE_MISS` for each one. The usual cause is a plan that walks a whole project's history; start from the listed IDs with `CROSS JOIN` or `INDEXED BY`. Then add the read to `TestRepeatedReviewReadsStaySmallAtRealSize`, which holds it to a page budget.

## Proof records

Executed proof, QA and validation records for this contract are in [records/development.md](records/development.md).
