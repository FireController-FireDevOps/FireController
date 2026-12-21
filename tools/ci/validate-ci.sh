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
# GitHub sometimes never starts a hosted macOS arm64 job ("not acquired by
# Runner of type hosted", capacity constraints; 3 develop pushes on
# 21 Dec 2026). On a develop push only, a macOS smoke that never ran a step,
# while every other native job passed, is a warning, not a red develop.
# Pull requests, and so main, still need the macOS smoke itself.
if [[ "$NATIVE_RESULT" != success && "${MACOS_UNACQUIRED:-}" == true && "$EVENT_NAME" == push && "$SOURCE_REF" == refs/heads/develop ]]; then
    echo "::warning::macOS native smoke was never started by GitHub (no hosted runner); develop push accepted without it."
else
    test "$NATIVE_RESULT" = success
fi
if [[ "$DEVELOPMENT" == true ]]; then
    test "$CONTAINER_RESULT" = success
fi

case "$RACE_MODE" in
    light)
        require_stack_pr
        test "$LINUX_RESULT" = skipped
        test "$NATIVE_OS" = '["windows-latest"]'
        ;;
    full)
            test "$LINUX_RESULT" = success
        if [[ "$MACOS_REUSE" == true ]]; then
            require_stack_pr
            test "$NATIVE_OS" = '["windows-latest"]'
        else
            test "$NATIVE_OS" = '["windows-latest","macos-latest"]'
        fi
        ;;
    *) exit 1 ;;
esac
