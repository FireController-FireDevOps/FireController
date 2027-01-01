#!/usr/bin/env bash
set -euo pipefail

case "${1:-}" in
    topology)
        # Front-full, middle-light: a same-repository PR whose base is another
        # PR branch runs no race. It reports stack-validate, which can never
        # satisfy main's required validate, also after the full-ci label asks for
        # a full run; the PR gets full CI on the next
        # event after it is retargeted to main or develop.
        policy=full
        if [[ "$GITHUB_EVENT_NAME" == pull_request && "$SAME_REPOSITORY" == true &&
              -n "$BASE_REF" && "$BASE_REF" != main && "$BASE_REF" != develop ]]; then
            policy=scoped
        fi
        printf 'policy=%s\n' "$policy" >> "$GITHUB_OUTPUT"
        ;;
    review)
        # Full race once reviews close (README.md#review-closed-race): a code
        # PR into main runs light until the FireController review gate on this
        # exact merge says reviews closed, then the gate reruns this run in
        # full. A light run reports review-validate, which never satisfies
        # main's required validate. Off until the repository variable
        # FC_REVIEW_RACE is "on"; the full-ci label always runs full.
        policy=full
        if [[ "$REVIEW_RACE" == on && "$GITHUB_EVENT_NAME" == pull_request &&
              "$SAME_REPOSITORY" == true && "$BASE_REF" == main &&
              "$HEAD_REF" != develop && "$DOCS_ONLY" != true && "$FULL_LABEL" != true ]]; then
            policy=review
            gate="$(timeout 20s gh api "repos/$GH_REPO/commits/$GITHUB_SHA/statuses?per_page=100" \
                --jq '[.[] | select(.context == "FireController review gate")][0] | "\(.state) \(.description)"' \
                2>/dev/null || true)"
            if [[ "$gate" == "success "* || "${gate#* }" == "Reviews closed."* ]]; then
                policy=full
            fi
            printf 'Review gate on this merge: %s\n' "${gate:-none}" >> "$GITHUB_STEP_SUMMARY"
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
        # See tools/ci/scheduling.md.
        mode=full
        if [[ ( "$STACK_POLICY" == scoped && "${FULL_LABEL:-false}" != true ) || "${REVIEW_POLICY:-full}" == review ]]; then
            mode=light
        fi
        printf 'mode=%s\n' "$mode" >> "$GITHUB_OUTPUT"
        printf 'Race policy: %s\n' "$mode" >> "$GITHUB_STEP_SUMMARY"
        ;;
    native)
        # Develop pushes skip macOS to save scarce hosted Macs; PRs into main still run it.
        if [[ "$RACE_MODE" == full && "$MACOS_REUSE" != true &&
              ! ( "$EVENT_NAME" == push && "$SOURCE_REF" == refs/heads/develop ) ]]; then
            printf '%s\n' 'os=["windows-latest","macos-latest"]' >> "$GITHUB_OUTPUT"
        else
            printf '%s\n' 'os=["windows-latest"]' >> "$GITHUB_OUTPUT"
        fi
        ;;
    *) exit 2 ;;
esac
