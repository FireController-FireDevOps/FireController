#!/usr/bin/env bash
set -euo pipefail

case "${1:-}" in
    topology)
        # Front-full, middle-light: a same-repository PR whose base is another
        # PR branch runs no race. It reports stack-validate, which can never
        # satisfy main's required validate; the PR gets full CI on the next
        # event after it is retargeted to main or develop.
        policy=full
        if [[ "$GITHUB_EVENT_NAME" == pull_request && "$SAME_REPOSITORY" == true &&
              -n "$BASE_REF" && "$BASE_REF" != main && "$BASE_REF" != develop ]]; then
            policy=scoped
        fi
        printf 'policy=%s\n' "$policy" >> "$GITHUB_OUTPUT"
        ;;
    race)
        # See tools/ci/scheduling.md.
        mode=full
        if [[ "$STACK_POLICY" == scoped ]]; then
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
