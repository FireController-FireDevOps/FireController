GO ?= go
GOFMT ?= gofmt
GO_TEST_PACKAGES ?= ./...
GO_TEST_RUN ?= .
GO_TEST_TIMEOUT ?= 20m
RACE_BASE ?= origin/main
GO_TEST_TMPFS ?= 0
ADOPTION_OBLIGATIONS_BUDGET_TEST := TestAdoptionObligationsMaximumBatchUsesOrdinaryWriteBudget
REVIEW_TRANSFER_BUDGET_TEST := TestReviewTransferMaximumBatchUsesOrdinaryWriteBudget
REVIEW_OBSERVATION_BUDGET_TEST := TestCurrentSummaryBulkObservationReplacementUsesOrdinaryWriteBudget
COORDINATION_IMPORT_BUDGET_TEST := TestPreparedMessagesMaximumMixedBatchUsesOrdinaryWriteBudget
COORDINATION_IMPORT_EXISTING_MIXED_TEST := TestPreparedMessagesMaximumMixedBatch
COORDINATION_IMPORT_EXISTING_SCALE_TEST := TestPreparedMessageImportExtendsTenThousandRetainedMessages
ROUND_OCCUPANCY_HISTORY_TEST := TestRoundOccupancyFilterRetainedHistory
ROUND_OCCUPANCY_PAGES_TEST := TestRoundOccupancyFilterPagesCompleteResults
PUBLICATION_SIZE_TEST := TestPublishEvidenceOversizedDetailRollsBackInitialProjection
HOSTED_POLLING_SCALE_TEST := TestHostedCompletionUnchangedPollingSurvivesJournalLimitAndRestart
# The representative search fixture measures the production deadline, which race instrumentation distorts.
SEARCH_REAL_SIZE_BUDGET_TEST := TestSearchStaysSmallAtRealSize
# Runs raced on a smaller history as well, so it stays out of ORDINARY_BUDGET_TESTS.
BACKFILL_REAL_SIZE_TEST := TestBackfillLargeHistoryRunsOnlineAndReadsStayCorrect
ORDINARY_BUDGET_TESTS := $(REVIEW_OBSERVATION_BUDGET_TEST)|$(COORDINATION_IMPORT_BUDGET_TEST)|$(COORDINATION_IMPORT_EXISTING_MIXED_TEST)|$(COORDINATION_IMPORT_EXISTING_SCALE_TEST)|$(ROUND_OCCUPANCY_HISTORY_TEST)|$(ROUND_OCCUPANCY_PAGES_TEST)|$(PUBLICATION_SIZE_TEST)|$(HOSTED_POLLING_SCALE_TEST)|$(ADOPTION_OBLIGATIONS_BUDGET_TEST)|$(SEARCH_REAL_SIZE_BUDGET_TEST)
ACTIONLINT ?= $(GO) run github.com/rhysd/actionlint/cmd/actionlint@v1.7.12

.PHONY: check check-steps workflow-check ci-selection-check fmt-check test test-race test-budgets test-changed vet build docs-check browser-check browser-build browser-types smoke browser-smoke

MACHINE_LOCK := python3 tools/ci/machine_lock.py run --
# GNU Make runs recursive recipe lines even with -n. Keep the submake for its
# preview, but do not run the lock wrapper in that mode.
CHECK_MACHINE_LOCK = $(if $(findstring n,$(filter-out --%,$(firstword $(MAKEFLAGS)))),,$(MACHINE_LOCK))

check:
	$(CHECK_MACHINE_LOCK) $(MAKE) check-steps

# When check is explicitly requested, its locked submake owns the complete
# check graph. Extra check-step goals in this parent must not run outside it.
CHECK_STEPS := workflow-check ci-selection-check browser-check fmt-check test docs-check
ifneq ($(filter check,$(MAKECMDGOALS)),)
check-steps $(CHECK_STEPS) test-race test-budgets vet: check
else
check-steps: $(CHECK_STEPS)

# actionlint v1.7.12 lacks GitHub concurrency.queue (upstream #657).
# CI selection validates workflow supersession and the absence of shared job lanes; every other lint error remains fatal.
workflow-check:
	$(ACTIONLINT) -ignore '^unexpected key "queue" for "concurrency" section[.] expected one of "cancel-in-progress", "group"$$' -shellcheck="" -pyflakes="" .github/workflows/*.yml

# Deploy fixtures create private files; a developer umask of 002 makes them group-writable.
# Deploy tests run under a symlinked TMPDIR: the helpers refuse noncanonical roots, so a test
# that hands them an unresolved temporary path fails here, not only on a developer machine.
ci-selection-check:
	python3 -m unittest discover -s tools/ci -p 'test_*.py'
	umask 022 && python3 -m unittest discover -s tools/release -p 'test_package_clients.py'
	umask 022 && python3 -c 'import os, subprocess, sys, tempfile; d = tempfile.TemporaryDirectory(); link = os.path.join(d.name, "tmp"); os.symlink(d.name, link); code = subprocess.run([sys.executable, "-m", "unittest", "discover", "-s", "tools/deploy", "-p", "test_*.py"], env={**os.environ, "TMPDIR": link}).returncode; d.cleanup(); sys.exit(code)'

fmt-check:
	@files="$$($(GOFMT) -l cmd internal tools)" || exit $$?; if [ -n "$$files" ]; then printf '%s\n' "$$files"; exit 1; fi

test: test-race
	$(MAKE) vet
	$(MAKE) test-budgets

test-race:
	$(GO) test -race -p=2 -timeout='$(GO_TEST_TIMEOUT)' -run '$(GO_TEST_RUN)' $(GO_TEST_PACKAGES) -skip '^($(ORDINARY_BUDGET_TESTS))$$'

test-budgets:
	@packages="$$( $(GO) list $(GO_TEST_PACKAGES) )" || exit $$?; \
	for package in $$packages; do \
		case "$$package" in \
			github.com/FireController-FireDevOps/FireController/internal/core) budget_tests='$(BACKFILL_REAL_SIZE_TEST)' ;; \
			github.com/FireController-FireDevOps/FireController/internal/adoptionholds) budget_tests='$(ADOPTION_OBLIGATIONS_BUDGET_TEST)' ;; \
			github.com/FireController-FireDevOps/FireController/internal/coordimport) budget_tests='$(COORDINATION_IMPORT_BUDGET_TEST) $(COORDINATION_IMPORT_EXISTING_MIXED_TEST) $(COORDINATION_IMPORT_EXISTING_SCALE_TEST)' ;; \
			github.com/FireController-FireDevOps/FireController/internal/reviews) budget_tests='$(REVIEW_TRANSFER_BUDGET_TEST) $(REVIEW_OBSERVATION_BUDGET_TEST)' ;; \
			github.com/FireController-FireDevOps/FireController/internal/reviewexec) budget_tests='$(ROUND_OCCUPANCY_HISTORY_TEST) $(ROUND_OCCUPANCY_PAGES_TEST) $(PUBLICATION_SIZE_TEST)' ;; \
			github.com/FireController-FireDevOps/FireController/internal/reviewruntime) budget_tests='$(HOSTED_POLLING_SCALE_TEST)' ;; \
			github.com/FireController-FireDevOps/FireController/internal/search) budget_tests='$(SEARCH_REAL_SIZE_BUDGET_TEST)' ;; \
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
	npm --prefix webapp run check

endif

test-changed:
	GO="$(GO)" python3 tools/ci/go-tests.py changed --base '$(RACE_BASE)' --timeout '$(GO_TEST_TIMEOUT)' $(if $(filter 1,$(GO_TEST_TMPFS)),--tmpfs)

build: browser-build
	CGO_ENABLED=0 $(GO) build -trimpath -o bin/fc ./cmd/fc
	CGO_ENABLED=0 $(GO) build -trimpath -o bin/fcd ./cmd/fcd
	CGO_ENABLED=0 $(GO) build -trimpath -o bin/fcmcp ./cmd/fcmcp

browser-build:
	npm --prefix webapp run build

browser-types:
	$(GO) run ./tools/browsertypes

# Requires the actual outputs from make build; no implicit rebuild.
smoke:
	$(GO) test -v -tags=packaged_smoke -run '^TestPackagedMapImportSmoke$$' -count=1 -timeout=60s ./tools/packagedsmoke
	$(GO) test -v -tags=packaged_smoke -run '^TestPackagedAgentEditsSmoke$$' -count=1 -timeout=60s ./tools/packagedsmoke
	$(GO) test -v -tags=packaged_smoke -run '^TestPackagedProjectManagementSmoke$$' -count=1 -timeout=60s ./tools/packagedsmoke
	$(GO) test -v -tags=packaged_smoke -run '^TestPackagedTextAuthoringSmoke$$' -count=1 -timeout=60s ./tools/packagedsmoke
	$(GO) test -v -vet=all -tags=packaged_smoke -run '^TestPackagedSmoke$$' -count=1 -timeout=60s ./tools/packagedsmoke
	$(GO) test -tags=packaged_smoke -run '^TestPackagedRetainedStateRestartSmoke$$' -count=1 -timeout=60s ./tools/packagedsmoke

# Requires built fcd and the browser installed for webapp's pinned Playwright.
browser-smoke:
	@test "$$($(GO) env GOOS)" = linux || { printf '%s\n' 'browser-smoke requires Linux' >&2; exit 1; }
	# Keep each fixture's package deadline independent of prior browser startup and cleanup.
	$(GO) test -tags=packaged_smoke -run '^TestPackagedBrowserSmoke$$' -count=1 -timeout=60s ./tools/packagedsmoke
	$(GO) test -tags=packaged_smoke -run '^TestBrowserFailureDiagnosticsRetained$$' -count=1 -timeout=60s ./tools/packagedsmoke
	$(GO) test -tags=packaged_smoke -run '^TestPackagedPublicBrowserSmoke$$' -count=1 -timeout=60s ./tools/packagedsmoke
	$(GO) test -tags=packaged_smoke -run '^TestPackagedEditorialBrowserSmoke$$' -count=1 -timeout=60s ./tools/packagedsmoke
	$(GO) test -tags=packaged_smoke -run '^(TestPictureFixtureServesHTML|TestPictureHarnessBoundsMissingOpenAndHTTP|TestPictureHarnessUsesExactPlaywrightRoot|TestPictureBrowserWrapperQuotesPaths|TestPictureBrowserGroupSignalPreflight|TestPagePictureServiceRejectsOversizedBody)$$' -count=1 -timeout=60s ./tools/packagedsmoke
	$(GO) test -tags=packaged_smoke -run '^TestPackagedPageShot$$' -count=1 -timeout=60s ./tools/packagedsmoke
	$(GO) test -tags=packaged_smoke -run '^(TestPackagedPagePictures|TestPagePictureServiceIsolation|TestPagePictureServiceRecoversFromAStuckBrowser)$$' -count=1 -timeout=180s ./tools/packagedsmoke

# Requires built fcd and an explicit rclone binary; uses disposable loopback S3.
.PHONY: offsite-smoke
offsite-smoke:
	@test -n "$(RCLONE)" || { printf '%s\n' 'offsite-smoke requires RCLONE=/absolute/path/to/rclone' >&2; exit 1; }
	@test -x "$(CURDIR)/bin/fcd" || { printf '%s\n' 'offsite-smoke requires bin/fcd from make build' >&2; exit 1; }
	FC_TEST_RCLONE="$(RCLONE)" FC_TEST_FCD="$(CURDIR)/bin/fcd" $(GO) test -tags=offsite_integration -run '^TestOffsiteRealRcloneS3AndCryptRecovery$$' -count=1 -timeout=180s ./internal/offsite
