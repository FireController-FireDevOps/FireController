GO ?= go
GOFMT ?= gofmt
GO_TEST_PACKAGES ?= ./...
GO_TEST_RUN ?= .
# Concurrent go test processes; 0 selects the CPU count, at most eight.
GO_TEST_JOBS ?= 0
GO_TEST_SHARDS ?= 1
GO_TEST_SHARD ?= 0
# Base for the race half of check-predeploy and for test-changed: packages changed since this ref.
RACE_BASE ?= origin/develop
# check-predeploy runs tests recorded at this many race seconds or more without race; CI races them.
PREDEPLOY_SLOW_SECONDS ?= 3
GO_TESTS := GO="$(GO)" python3 tools/ci/go-tests.py
RCLONE ?= rclone
REVIEW_TRANSFER_BUDGET_TEST := TestReviewTransferMaximumBatchUsesOrdinaryWriteBudget
REVIEW_OBSERVATION_BUDGET_TEST := TestCurrentSummaryBulkObservationReplacementUsesOrdinaryWriteBudget
COORDINATION_IMPORT_BUDGET_TEST := TestPreparedMessagesMaximumMixedBatchUsesOrdinaryWriteBudget
ADOPTION_OBLIGATIONS_BUDGET_TEST := TestAdoptionObligationsMaximumBatchUsesOrdinaryWriteBudget
EXTERNAL_HOSTED_BUDGET_TEST := TestExternalHostedMaximumInventoryUsesOrdinaryWriteBudget
EXECUTION_QUEUE_BUDGET_TEST := TestExecutionQueueMaximumUsesOrdinaryWriteBudget
ROUND_OCCUPANCY_HISTORY_TEST := TestRoundOccupancyFilterRetainedHistory
ROUND_OCCUPANCY_PAGES_TEST := TestRoundOccupancyFilterPagesCompleteResults
PUBLICATION_SIZE_TEST := TestPublishEvidenceOversizedDetailRollsBackInitialProjection
HOSTED_POLLING_SCALE_TEST := TestHostedCompletionUnchangedPollingSurvivesJournalLimitAndRestart
REVIEW_REAL_SIZE_TEST := TestRepeatedReviewReadsStaySmallAtRealSize
SEARCH_REAL_SIZE_TEST := TestSearchStaysSmallAtRealSize
RECOVERY_HISTORY_BUDGET_TEST := TestRecoveryHistoryCapacityPreservesUsableCoordinationAndRestorableBundles
MCP_HISTORY_BUDGET_TEST := TestJobHistoryEncodedPagesAcrossCLIAndSDK
# Runs raced on a smaller history as well, so it stays out of ORDINARY_BUDGET_TESTS.
BACKFILL_REAL_SIZE_TEST := TestBackfillLargeHistoryRunsOnlineAndReadsStayCorrect
ORDINARY_BUDGET_TESTS := $(REVIEW_TRANSFER_BUDGET_TEST)|$(REVIEW_OBSERVATION_BUDGET_TEST)|$(COORDINATION_IMPORT_BUDGET_TEST)|$(ADOPTION_OBLIGATIONS_BUDGET_TEST)|$(EXTERNAL_HOSTED_BUDGET_TEST)|$(EXECUTION_QUEUE_BUDGET_TEST)|$(ROUND_OCCUPANCY_HISTORY_TEST)|$(ROUND_OCCUPANCY_PAGES_TEST)|$(PUBLICATION_SIZE_TEST)|$(HOSTED_POLLING_SCALE_TEST)|$(MCP_HISTORY_BUDGET_TEST)|$(REVIEW_REAL_SIZE_TEST)|$(SEARCH_REAL_SIZE_TEST)|$(RECOVERY_HISTORY_BUDGET_TEST)
COHORT_INTEGRATION_TESTS := TestLifecycleBatchedCohortDoesNotCreditLateWatch|TestLifecycleBatchedCohortStopsPartnerAfterProviderLimit|TestLifecycleCohortRealProviderPublication|TestLifecycleMetadataPairActualProviderPublication|TestLifecycleMetadataQualificationActualProvider|TestLifecycleRequiredCIBatchActualPublication|TestLifecycleSuiteQualificationLimitPreservesCooldownAndEvidence|TestLifecycleSuiteQualificationUsesActualCredentialAndReservation
ACTIONLINT ?= $(GO) run github.com/rhysd/actionlint/cmd/actionlint@v1.7.12

.PHONY: hooks pre-push-check check check-steps batch-gate batch-gate-local check-predeploy check-predeploy-steps test-predeploy test-changed workflow-check race-durations-refresh ci-selection-check fmt-check test test-race test-budgets test-cohort-integration vet build docs-check browser-types browser-check browser-build demo demo-build demo-walk site-pack smoke browser-smoke browser-snapshot offsite-smoke test-budgets-steps test-cohort-integration-steps offsite-smoke-steps smoke-steps browser-smoke-steps

# Heavy local gates queue behind one machine-wide lock; see tools/ci/README.md#machine-lock.
MACHINE_LOCK := python3 tools/ci/machine_lock.py run --
# Recursive Make recipes are executed to preview substeps even under -n.
# In that mode run the submake alone; do not acquire a machine lock.
CHECK_MACHINE_LOCK = $(if $(findstring n,$(filter-out --%,$(firstword $(MAKEFLAGS)))),,$(MACHINE_LOCK))

check:
	$(CHECK_MACHINE_LOCK) $(MAKE) check-steps

# Lighter local gate before a deploy, run once on the integrated tree: race on the
# packages changed since RACE_BASE except their slow tests, every other test without
# race. Results are cached between local reruns. CI runs the full race suite fresh.
check-predeploy:
	$(CHECK_MACHINE_LOCK) $(MAKE) check-predeploy-steps

# The gate before a deploy: CI's full run of this exact commit on a claude/batch-test-*
# branch. deploy.py needs its record of the commit.
batch-gate:
	python3 tools/ci/batch_gate.py

# The same record from checks run here, for an urgent live fix that can't wait for CI.
batch-gate-local:
	python3 tools/ci/batch_gate.py --local

check-predeploy-steps: workflow-check ci-selection-check browser-check fmt-check test-predeploy docs-check

CHECK_STEPS := workflow-check ci-selection-check browser-check browser-snapshot fmt-check test docs-check
# The locked child owns this graph; explicit parent goals must not repeat it.
ifneq ($(filter check,$(MAKECMDGOALS)),)
check-steps $(CHECK_STEPS) test-race test-budgets vet: check
else
check-steps: $(CHECK_STEPS)

# actionlint v1.7.12 lacks GitHub concurrency.queue (upstream #657).
# CI selection validates workflow supersession and the publication lock; every other lint error remains fatal.
workflow-check:
	$(ACTIONLINT) -ignore '^unexpected key "queue" for "concurrency" section[.] expected one of "cancel-in-progress", "group"$$' -shellcheck="" -pyflakes="" .github/workflows/*.yml

# Deploy fixtures create private files; a developer umask of 002 makes them group-writable.
# Deploy tests run under a symlinked TMPDIR: the helpers refuse noncanonical roots, so a test
# that hands them an unresolved temporary path fails here, not only on a developer machine.
race-durations-refresh:
	python3 tools/ci/go-tests.py refresh

ci-selection-check:
	python3 -m unittest discover -s tools/ci -p 'test_*.py'
	umask 022 && python3 -c 'import os, subprocess, sys, tempfile; d = tempfile.TemporaryDirectory(); link = os.path.join(d.name, "tmp"); os.symlink(d.name, link); code = subprocess.run([sys.executable, "-m", "unittest", "discover", "-s", "tools/deploy", "-p", "test_*.py"], env={**os.environ, "TMPDIR": link}).returncode; d.cleanup(); sys.exit(code)'
	umask 022 && python3 -B -m unittest discover -s tools/install -p 'test_*.py'
	python3 -m unittest discover -s tools/diagnostics -p 'test_*.py'
	python3 -m unittest discover -s tools/release -p 'test_*.py'
	umask 022 && python3 -B -m unittest discover -s tools/restore-proof -p 'test_*.py'
	python3 -m unittest discover -s tools/recovery -p 'test_*.py'
	python3 tools/ci/test-coverage.py
# Page-picture helper tests: no browser, plain Node.
	node --test tools/pageshot/capture-boundaries.test.mjs tools/pageshot/profile.test.mjs tools/pageshot/retention-and-failures.test.mjs tools/pageshot/service-startup.test.mjs

# One-time per clone: git runs .githooks/pre-push (format checks on pushed files).
hooks:
	git config core.hooksPath .githooks

# The fast checks the pre-push hook runs: gofmt, Prettier and docs on changed files (BASE defaults to the merge base with origin/develop).
pre-push-check:
	tools/ci/pre-push-check.sh $(BASE)

fmt-check:
	@files="$$($(GOFMT) -l cmd internal tools)" || exit $$?; if [ -n "$$files" ]; then printf '%s\n' "$$files"; exit 1; fi

# Keep deadline gates after race work, including with a parallel outer make.
test: test-race
	$(MAKE) test-budgets
	$(MAKE) vet

# Duration-balanced slices on concurrent workers; see tools/ci/README.md.
test-race:
	$(GO_TESTS) run --race --jobs $(GO_TEST_JOBS) --shards $(GO_TEST_SHARDS) --shard $(GO_TEST_SHARD) --packages '$(GO_TEST_PACKAGES)' --run '$(GO_TEST_RUN)' --skip '$(ORDINARY_BUDGET_TESTS)' $(if $(GO_TEST_LOGS),--keep-logs '$(GO_TEST_LOGS)')

test-budgets:
	$(CHECK_MACHINE_LOCK) $(MAKE) test-budgets-steps

test-budgets-steps:
	@packages="$$( $(GO) list $(GO_TEST_PACKAGES) )" || exit $$?; \
	for package in $$packages; do \
		case "$$package" in \
			github.com/FireController-FireDevOps/FireController/internal/core) budget_tests='$(BACKFILL_REAL_SIZE_TEST)' ;; \
			github.com/FireController-FireDevOps/FireController/internal/coordimport) budget_tests='$(COORDINATION_IMPORT_BUDGET_TEST)' ;; \
			github.com/FireController-FireDevOps/FireController/internal/reviews) budget_tests='$(REVIEW_TRANSFER_BUDGET_TEST) $(REVIEW_OBSERVATION_BUDGET_TEST)' ;; \
			github.com/FireController-FireDevOps/FireController/internal/adoptionholds) budget_tests='$(ADOPTION_OBLIGATIONS_BUDGET_TEST)' ;; \
			github.com/FireController-FireDevOps/FireController/internal/reviewexec) budget_tests='$(EXTERNAL_HOSTED_BUDGET_TEST) $(EXECUTION_QUEUE_BUDGET_TEST) $(ROUND_OCCUPANCY_HISTORY_TEST) $(ROUND_OCCUPANCY_PAGES_TEST) $(PUBLICATION_SIZE_TEST) $(REVIEW_REAL_SIZE_TEST)' ;; \
			github.com/FireController-FireDevOps/FireController/internal/reviewruntime) budget_tests='$(HOSTED_POLLING_SCALE_TEST)' ;; \
			github.com/FireController-FireDevOps/FireController/internal/mcpadapter) budget_tests='$(MCP_HISTORY_BUDGET_TEST)' ;; \
			github.com/FireController-FireDevOps/FireController/internal/search) budget_tests='$(SEARCH_REAL_SIZE_TEST)' ;; \
			github.com/FireController-FireDevOps/FireController/internal/backup) budget_tests='$(RECOVERY_HISTORY_BUDGET_TEST)' ;; \
			*) continue ;; \
		esac; \
		for budget_test in $$budget_tests; do \
		names="$$( $(GO) test -race=false -list "^$$budget_test$$" "$$package" )" || exit $$?; \
		printf '%s\n' "$$names" | grep -Fx -- "$$budget_test" >/dev/null || { printf 'Ordinary runtime budget test was not discovered: %s / %s\n' "$$package" "$$budget_test" >&2; exit 1; }; \
		$(GO) test -race=false -v -count=1 -timeout=20m -run "^$$budget_test$$" "$$package" || exit $$?; \
		done; \
	done

vet:
	$(GO) vet $(GO_TEST_PACKAGES)

docs-check:
	npm run docs:check
	$(GO) test -count=1 -run '^TestDocumentedCommandsAndToolsExist$$' ./internal/cli

browser-check:
	$(GO) test -count=1 ./tools/browsertypes
	npm --prefix webapp run check

# Deterministic PR queue row snapshot (webapp/snapshot/). Not part of check-predeploy,
# so it never holds up a deploy. UPDATE=1 rewrites the snapshot after an intended change.
browser-snapshot:
	npm --prefix webapp run snapshot -- $(if $(UPDATE),-u)

# The website on made-up data that never moves; see docs/demo.md.
demo:
	npm --prefix webapp run demo

demo-build:
	npm --prefix webapp run demo:build

# Opens every demo page at desktop and phone size. Needs `make demo` running.
demo-walk:
	node webapp/scripts/demo-walk.mjs

# Pictures of the whole site from one to three versions; see docs/demo.md.
# Example: make site-pack VERSIONS="Live=origin/develop New=HEAD"
site-pack:
	node webapp/scripts/site-pack.mjs $(or $(VERSIONS),HEAD) $(if $(ONLY),--only "$(ONLY)") $(if $(TITLE),--title "$(TITLE)")

endif

test-predeploy:
	$(GO_TESTS) run --no-race --cache --jobs $(GO_TEST_JOBS) --packages '$(GO_TEST_PACKAGES)' --retry-failed --predeploy-base '$(RACE_BASE)' --slow-seconds $(PREDEPLOY_SLOW_SECONDS) --skip '$(ORDINARY_BUDGET_TESTS)'
	$(GO_TESTS) run --race --cache --jobs $(GO_TEST_JOBS) --packages '$(GO_TEST_PACKAGES)' --retry-failed --predeploy-base '$(RACE_BASE)' --slow-seconds $(PREDEPLOY_SLOW_SECONDS) --skip '$(ORDINARY_BUDGET_TESTS)'
	$(MAKE) test-budgets
	$(MAKE) vet

# Quick check while developing: plain, cached tests of the packages changed since RACE_BASE,
# plus the PR row snapshot when webapp/ changed (committed or not).
test-changed:
	$(GO_TESTS) run --no-race --cache --jobs $(GO_TEST_JOBS) --packages '$(GO_TEST_PACKAGES)' --retry-failed --changed-since '$(RACE_BASE)' --skip '$(ORDINARY_BUDGET_TESTS)'
	@if [ -n "$$(git diff --name-only '$(RACE_BASE)' -- webapp; git ls-files --others --exclude-standard -- webapp)" ]; then $(MAKE) browser-snapshot; fi

# Loopback-only tagged provider/publication fixtures are absent from ordinary race discovery.
test-cohort-integration:
	$(CHECK_MACHINE_LOCK) $(MAKE) test-cohort-integration-steps

test-cohort-integration-steps:
	$(GO) test -v -race -tags=cohortintegration -count=1 -p=2 -timeout=5m -run '^($(COHORT_INTEGRATION_TESTS))$$' ./internal/reviewexec

build: browser-build
	CGO_ENABLED=0 $(GO) build -trimpath -o bin/fc ./cmd/fc
	CGO_ENABLED=0 $(GO) build -trimpath -o bin/fcd ./cmd/fcd
	CGO_ENABLED=0 $(GO) build -trimpath -o bin/fcmcp ./cmd/fcmcp

# Regenerate webapp/src/generated/api-types.ts from the Go response structs.
# go test ./tools/browsertypes fails while the committed output is stale.
browser-types:
	$(GO) run ./tools/browsertypes

browser-build:
	npm --prefix webapp run build

# Explicit opt-in: actual packaged operator commands and rclone over loopback S3.
# The default fixture is disposable; FC_TEST_S3_ENDPOINT can select local MinIO.
offsite-smoke:
	$(CHECK_MACHINE_LOCK) $(MAKE) offsite-smoke-steps

offsite-smoke-steps:
	@test -n "$(RCLONE)" || { printf '%s\n' 'offsite-smoke requires RCLONE=/absolute/path/to/rclone' >&2; exit 1; }
	@test -x "$(CURDIR)/bin/fcd" || { printf '%s\n' 'offsite-smoke requires bin/fcd from make build' >&2; exit 1; }
	FC_TEST_RCLONE="$(RCLONE)" FC_TEST_FCD="$(CURDIR)/bin/fcd" $(GO) test -tags=offsite_integration -run '^(TestOffsiteRealRcloneS3AndCryptRecovery|TestOffsiteRealRcloneExactReceiptDownload)$$' -count=1 -timeout=180s ./internal/offsite
	umask 022 && FC_TEST_RCLONE="$(RCLONE)" FC_TEST_FCD="$(CURDIR)/bin/fcd" python3 -B -m unittest discover -s tools/restore-proof -p 'test_*.py' -k RestoreProofRealTransport

# Requires the actual outputs from make build; no implicit rebuild.
smoke:
	$(CHECK_MACHINE_LOCK) $(MAKE) smoke-steps

smoke-steps:
	$(GO) test -v -tags=packaged_smoke -run '^TestPackagedUncertainUsageRecovery$$' -count=1 -timeout=60s ./tools/packagedsmoke
	$(GO) test -v -vet=all -tags=packaged_smoke -run '^TestPackagedSmoke$$' -count=1 -timeout=60s ./tools/packagedsmoke
	$(GO) test -v -tags=packaged_smoke -run '^TestPackagedRemoteMCP$$' -count=1 -timeout=60s ./tools/packagedsmoke
	$(GO) test -v -tags=packaged_smoke -run '^TestPackagedMapImportSmoke$$' -count=1 -timeout=60s ./tools/packagedsmoke
	$(GO) test -v -tags=packaged_smoke -run '^TestPackagedAgentEditsSmoke$$' -count=1 -timeout=60s ./tools/packagedsmoke

# Requires built fcd and the browser installed for webapp's pinned Playwright.
browser-smoke:
	$(CHECK_MACHINE_LOCK) $(MAKE) browser-smoke-steps

browser-smoke-steps:
	@test "$$($(GO) env GOOS)" = linux || { printf '%s\n' 'browser-smoke requires Linux' >&2; exit 1; }
	node webapp/scripts/pill-label-fit.mjs
	node webapp/scripts/fact-strip-align.mjs
	node webapp/scripts/header-name-font.mjs
	$(GO) test -v -tags=packaged_smoke -run '^TestPackagedBrowserSmoke$$' -count=1 -timeout=70s ./tools/packagedsmoke
	$(GO) test -tags=packaged_smoke -run '^TestPackagedEditorialBrowserSmoke$$' -count=1 -timeout=60s ./tools/packagedsmoke
	$(GO) test -tags=packaged_smoke -run '^TestPackagedPublicBrowserSmoke$$' -count=1 -timeout=60s ./tools/packagedsmoke
	$(GO) test -v -tags=packaged_smoke -run '^TestPackagedSessionFailureBrowserSmoke$$' -count=1 -timeout=60s ./tools/packagedsmoke
	$(GO) test -tags=packaged_smoke -run '^TestPackagedBusyMergedHeadBrowserSmoke$$' -count=1 -timeout=60s ./tools/packagedsmoke
	$(GO) test -tags=packaged_smoke -run '^(TestPackagedProjectSwitchBrowserSmoke|TestPackagedRefreshBrowserSmoke|TestPackagedMultiProjectBrowserSmoke|TestProjectSwitchBrowserDriverSyntax)$$' -count=1 -timeout=180s ./tools/packagedsmoke
	$(GO) test -tags=packaged_smoke -run '^(TestBrowser.*Diagnostic.*|TestEditorial.*|TestPackagedShutdownDiagnostic.*|TestPackagedStartupPhase.*|TestSubagentProxyCanceledDialCleanup)$$' -count=1 -timeout=60s ./tools/packagedsmoke
	$(GO) test -tags=packaged_smoke -run '^TestPackagedSubagentReportsSmoke$$' -count=1 -timeout=60s ./tools/packagedsmoke
	$(GO) test -v -tags=packaged_smoke -run '^TestPackagedReviewArchiveSmoke$$' -count=1 -timeout=60s ./tools/packagedsmoke
	$(GO) test -tags=packaged_smoke -run '^(TestPictureFixtureServesHTML|TestPictureHarnessUsesExactPlaywrightRoot|TestPictureBrowserWrapperQuotesPaths|TestPictureBrowserGroupSignalPreflight)$$' -count=1 -timeout=60s ./tools/packagedsmoke
	$(GO) test -tags=packaged_smoke -run '^TestPackagedPageShot$$' -count=1 -timeout=60s ./tools/packagedsmoke
	$(GO) test -tags=packaged_smoke -run '^TestPackagedJobFilesBrowser$$' -count=1 -timeout=60s ./tools/packagedsmoke
	$(GO) test -tags=packaged_smoke -run '^(TestPackagedPagePictures|TestPagePictureServiceIsolation|TestPagePictureServiceRecoversFromAStuckBrowser)$$' -count=1 -timeout=180s ./tools/packagedsmoke
