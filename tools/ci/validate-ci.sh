#!/usr/bin/env bash
# Validate the required graph independently of its job conditions.
set -euo pipefail

test "$CHANGES_RESULT" = success
test "$STATIC_RESULT" = success

case "$DOCS_ONLY" in
    true)
        test "$QUALIFICATION_RESULT" = skipped
        test "$NATIVE_RESULT" = skipped
        if [[ "$DEVELOPMENT" == true ]]; then
            test "$CONTAINER_RESULT" = skipped
        fi
        if [[ "$DEVELOPMENT" != true || ( "$BASE_REF" != main && "$SOURCE_REF" != refs/heads/develop ) ]]; then
            test "$LINUX_RESULT" = skipped
            exit 0
        fi
        test "$LINUX_RESULT" = success
        exit 0
        ;;
    false) ;;
    *) exit 1 ;;
esac

if [[ "$DEVELOPMENT" == true && "$WEBSITE_ONLY" == true ]]; then
    test "$EVENT_NAME" = push
    test "$SOURCE_REF" = refs/heads/develop
    test "$RACE_MODE" = full
    test "$LINUX_RESULT" = success
    test "$QUALIFICATION_RESULT" = success
    test "$CONTAINER_RESULT" = success
    test "$NATIVE_RESULT" = skipped
    exit 0
fi

test "$WEBSITE_ONLY" != true

require_stack_pr() {
    test "$EVENT_NAME" = pull_request
    test "$SAME_REPOSITORY" = true
    test -n "$BASE_REF"
    test "$BASE_REF" != main
    test "$BASE_REF" != develop
}

# A code PR into main whose reviews are still open (README.md#review-closed-race).
require_review_pr() {
    test "$EVENT_NAME" = pull_request
    test "$SAME_REPOSITORY" = true
    test "$BASE_REF" = main
    test "${HEAD_REF:-}" != develop
}

if [[ "$HEAVY_REUSE" == true ]]; then
    require_stack_pr
    test "$RACE_MODE" = full
    test "$MACOS_REUSE" = true
    test "$NATIVE_OS" = '["windows-latest"]'
    test "$LINUX_RESULT" = skipped
    test "$QUALIFICATION_RESULT" = skipped
    test "$NATIVE_RESULT" = skipped
    if [[ "$DEVELOPMENT" == true ]]; then
        test "$CONTAINER_RESULT" = skipped
    fi
    exit 0
fi

test "$QUALIFICATION_RESULT" = success
# A macOS smoke job GitHub never gave a runner holds nothing up (Ben, 23 Dec);
# Windows and any Mac that ran must still pass.
test "$NATIVE_RESULT" = success || test "${NATIVE_MACOS_LOST:-false}" = true
if [[ "$DEVELOPMENT" == true ]]; then
    test "$CONTAINER_RESULT" = success
fi

case "$RACE_MODE" in
    light)
        if [[ "$BASE_REF" == main ]]; then
            require_review_pr
        else
            require_stack_pr
        fi
        test "$LINUX_RESULT" = skipped
        test "$NATIVE_OS" = '["windows-latest"]'
        ;;
    full)
        test "$LINUX_RESULT" = success
        if [[ "$MACOS_REUSE" == true ]]; then
            require_stack_pr
            test "$NATIVE_OS" = '["windows-latest"]'
        elif [[ "$EVENT_NAME" == push && "$SOURCE_REF" == refs/heads/develop ]]; then
            # Develop pushes skip macOS; PRs into main still run it.
            test "$NATIVE_OS" = '["windows-latest"]'
        else
            test "$NATIVE_OS" = '["windows-latest","macos-latest"]'
        fi
        ;;
    *) exit 1 ;;
esac
