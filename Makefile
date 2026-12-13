GO ?= go
GOFMT ?= gofmt
GO_TEST_PACKAGES ?= ./...
GO_TEST_RUN ?= .
GO_TEST_TIMEOUT ?= 20m
RACE_BASE ?= origin/main
GO_TEST_TMPFS ?= 0
ACTIONLINT ?= $(GO) run github.com/rhysd/actionlint/cmd/actionlint@v1.7.12

.PHONY: check check-steps workflow-check ci-selection-check fmt-check test test-race test-changed vet build docs-check browser-check browser-build smoke browser-smoke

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
check-steps $(CHECK_STEPS) test-race vet: check
else
check-steps: $(CHECK_STEPS)

# actionlint v1.7.12 lacks GitHub concurrency.queue (upstream #657).
# CI selection validates workflow supersession and the absence of shared job lanes; every other lint error remains fatal.
workflow-check:
	$(ACTIONLINT) -ignore '^unexpected key "queue" for "concurrency" section[.] expected one of "cancel-in-progress", "group"$$' -shellcheck="" -pyflakes="" .github/workflows/ci.yml

ci-selection-check:
	python3 -m unittest discover -s tools/ci -p 'test_*.py'

fmt-check:
	@files="$$($(GOFMT) -l cmd internal tools)" || exit $$?; if [ -n "$$files" ]; then printf '%s\n' "$$files"; exit 1; fi

test: test-race
	$(MAKE) vet

test-race:
	$(GO) test -race -p=2 -timeout='$(GO_TEST_TIMEOUT)' -run '$(GO_TEST_RUN)' $(GO_TEST_PACKAGES)

vet:
	$(GO) vet $(GO_TEST_PACKAGES)

docs-check:
	npm run docs:check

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

# Requires the actual outputs from make build; no implicit rebuild.
smoke:
	$(GO) test -v -tags=packaged_smoke -run '^TestPackagedProjectManagementSmoke$$' -count=1 -timeout=60s ./tools/packagedsmoke
	$(GO) test -v -tags=packaged_smoke -run '^TestPackagedRunSelectionSmoke$$' -count=1 -timeout=60s ./tools/packagedsmoke
	$(GO) test -v -tags=packaged_smoke -run '^TestPackagedOperationReadsSmoke$$' -count=1 -timeout=60s ./tools/packagedsmoke
	$(GO) test -v -tags=packaged_smoke -run '^TestPackagedCarriedAdoptionSmoke$$' -count=1 -timeout=60s ./tools/packagedsmoke
	$(GO) test -v -tags=packaged_smoke -run '^TestPackagedRoundControlsSmoke$$' -count=1 -timeout=60s ./tools/packagedsmoke
	$(GO) test -v -vet=all -tags=packaged_smoke -run '^TestPackagedSmoke$$' -count=1 -timeout=60s ./tools/packagedsmoke
	$(GO) test -tags=packaged_smoke -run '^TestPackagedUpgradeSmoke$$' -count=1 -timeout=60s ./tools/packagedsmoke
	$(GO) test -tags=packaged_smoke -run '^TestPackagedPublicationSmoke$$' -count=1 -timeout=60s ./tools/packagedsmoke
	FC_SMOKE_BIN_DIR="$(CURDIR)/bin" $(GO) test -v -tags=packaged_smoke -run '^TestPackagedHostedSubmittedSourceRetention$$' -count=1 -timeout=60s ./internal/backup
	$(GO) test -tags=packaged_smoke -run '^TestPackagedTransferSmoke$$' -count=1 -timeout=60s ./tools/packagedsmoke

# Requires built fcd and the browser installed for webapp's pinned Playwright.
browser-smoke:
	@test "$$($(GO) env GOOS)" = linux || { printf '%s\n' 'browser-smoke requires Linux' >&2; exit 1; }
	$(GO) test -tags=packaged_smoke -run '^Test(PackagedBrowserSmoke|BrowserFailureDiagnosticsRetained)$$' -count=1 -timeout=60s ./tools/packagedsmoke
	$(GO) test -tags=packaged_smoke -run '^TestPackagedPublicBrowserSmoke$$' -count=1 -timeout=60s ./tools/packagedsmoke

# Requires built fcd and an explicit rclone binary; uses disposable loopback S3.
.PHONY: offsite-smoke
offsite-smoke:
	@test -n "$(RCLONE)" || { printf '%s\n' 'offsite-smoke requires RCLONE=/absolute/path/to/rclone' >&2; exit 1; }
	@test -x "$(CURDIR)/bin/fcd" || { printf '%s\n' 'offsite-smoke requires bin/fcd from make build' >&2; exit 1; }
	FC_TEST_RCLONE="$(RCLONE)" FC_TEST_FCD="$(CURDIR)/bin/fcd" $(GO) test -tags=offsite_integration -run '^TestOffsiteRealRcloneS3AndCryptRecovery$$' -count=1 -timeout=180s ./internal/offsite
