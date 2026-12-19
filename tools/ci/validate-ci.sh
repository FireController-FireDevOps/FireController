#!/usr/bin/env bash
# Validate the required graph independently of its job conditions.
set -euo pipefail

test "$CHANGES_RESULT" = success
test "$STATIC_RESULT" = success

if [[ "$EVENT_NAME" == workflow_dispatch ]]; then
    # Dispatch runs the full graph. The skipped reuse selector may leave empty outputs.
    [[ "$DOCS_ONLY" == false && "$WEBSITE_ONLY" == false && "$RACE_MODE" == full ]]
    [[ "$DEVELOPMENT" == true || "$DEVELOPMENT" == false ]]
    [[ -z "$HEAVY_REUSE" || "$HEAVY_REUSE" == false ]]
    [[ -z "$MACOS_REUSE" || "$MACOS_REUSE" == false ]]
fi

# This stack workflow requires full checks for a protected pull-request comparison.
# Retain the separate development workflow's existing docs-only contract.
if [[ "$DEVELOPMENT" != true && "$EVENT_NAME" == pull_request &&
      ( "$BASE_REF" == [Mm][Aa][Ii][Nn] || "$BASE_REF" == [Dd][Ee][Vv][Ee][Ll][Oo][Pp] ) ]]; then
    [[ "$DOCS_ONLY" == false && "$RACE_MODE" == full ]]
fi

case "$DOCS_ONLY" in
    true)
        test "$QUALIFICATION_RESULT" = skipped
        test "$NATIVE_RESULT" = skipped
        if [[ "$DEVELOPMENT" == true ]]; then
            test "$CONTAINER_RESULT" = skipped
        fi
        if [[ "$DEVELOPMENT" != true || ( "$BASE_REF" != [Mm][Aa][Ii][Nn] && "$SOURCE_REF" != refs/heads/develop ) ]]; then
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
    test -z "$RACE_PACKAGES$RACE_SHARDS"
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
    # Actions compares the protected names case-insensitively.
    [[ "$BASE_REF" != [Mm][Aa][Ii][Nn] && "$BASE_REF" != [Dd][Ee][Vv][Ee][Ll][Oo][Pp] ]]
}

if [[ "$HEAVY_REUSE" == true ]]; then
    require_stack_pr
    test "$RACE_MODE" = full
    test -z "$RACE_PACKAGES$RACE_SHARDS"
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
test "$NATIVE_RESULT" = success
if [[ "$DEVELOPMENT" == true ]]; then
    test "$CONTAINER_RESULT" = success
fi

case "$RACE_MODE" in
    light)
        require_stack_pr
        [[ "$IS_DRAFT" == true || "$IS_DRAFT" == false ]]
        test -z "$RACE_PACKAGES$RACE_SHARDS"
        test "$LINUX_RESULT" = skipped
        test "$NATIVE_OS" = '["windows-latest"]'
        ;;
    scoped)
        require_stack_pr
        test -n "$RACE_PACKAGES"
        test -n "$RACE_SHARDS"
        test "$LINUX_RESULT" = success
        test "$NATIVE_OS" = '["windows-latest"]'
        ;;
    draft)
        require_stack_pr
        test "$IS_DRAFT" = true
        test -z "$RACE_PACKAGES$RACE_SHARDS"
        test "$LINUX_RESULT" = skipped
        test "$NATIVE_OS" = '["windows-latest"]'
        ;;
    full)
        test -z "$RACE_PACKAGES$RACE_SHARDS"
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
