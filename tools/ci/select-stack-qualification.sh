#!/usr/bin/env bash
set -euo pipefail

case "${1:-}" in
    topology)
        policy=full
        # Only ordinary same-repository comparisons behind a non-protected base are light.
        # Match Actions check naming for case-insensitive protected names.
        if [[ "$GITHUB_EVENT_NAME" == pull_request && "$SAME_REPOSITORY" == true &&
              -n "$BASE_REF" && "$BASE_REF" != [Mm][Aa][Ii][Nn] &&
              "$BASE_REF" != [Dd][Ee][Vv][Ee][Ll][Oo][Pp] ]]; then
            policy=light
        fi
        printf 'policy=%s\n' "$policy" >> "$GITHUB_OUTPUT"
        ;;
    label)
        # Read live: a rerun repeats the labels its event first carried.
        full=false
        for pause in 2 5 0; do
            if labels="$(timeout 20s gh api "repos/$GH_REPO/issues/$PR_NUMBER/labels?per_page=100" --jq '.[].name')"; then
                if grep -Fxq full-ci <<< "$labels"; then full=true; fi
                break
            fi
            sleep "$pause"
        done
        printf 'full=%s\n' "$full" >> "$GITHUB_OUTPUT"
        ;;
    race)
        mode=full
        if [[ "$STACK_POLICY" == light && "${FULL_LABEL:-false}" != true ]]; then
            mode=light
        elif [[ "$STACK_POLICY" == scoped ]]; then
            if [[ "$IS_DRAFT" == true ]]; then
                mode=draft
            elif [[ "$GO_READY" == success ]] &&
                timeout 30s git fetch --no-tags --depth=1 origin "$PR_BASE" &&
                plan="$(timeout 170s python3 tools/ci/go-tests.py pr-race-scope --base "$PR_BASE" --head "$GITHUB_SHA" --pr-head "$PR_HEAD")"; then
                mode=scoped
                printf '%s\n' "$plan" >> "$GITHUB_OUTPUT"
                printf 'Scoped stack race plan:\n\n```\n%s\n```\n' "$plan" >> "$GITHUB_STEP_SUMMARY"
            else
                echo 'Full race selected because the changed-package plan could not be proved.' >> "$GITHUB_STEP_SUMMARY"
            fi
        fi
        printf 'mode=%s\n' "$mode" >> "$GITHUB_OUTPUT"
        printf 'Race policy: %s\n' "$mode" >> "$GITHUB_STEP_SUMMARY"
        ;;
    native)
        if [[ "$RACE_MODE" == full && "$MACOS_REUSE" != true ]]; then
            printf '%s\n' 'os=["windows-latest","macos-latest"]' >> "$GITHUB_OUTPUT"
        else
            printf '%s\n' 'os=["windows-latest"]' >> "$GITHUB_OUTPUT"
        fi
        ;;
    *) exit 2 ;;
esac
