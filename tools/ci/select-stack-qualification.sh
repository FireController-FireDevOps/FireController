#!/usr/bin/env bash
set -euo pipefail

case "${1:-}" in
    topology)
        policy=full
        # Ready comparisons always need full qualification; only drafts can scope.
        # Match the case-insensitive protected-target checks in Actions.
        if [[ "$GITHUB_EVENT_NAME" == pull_request && "$SAME_REPOSITORY" == true &&
              "${IS_DRAFT:-}" == true &&
              -n "$BASE_REF" && "$BASE_REF" != [Mm][Aa][Ii][Nn] &&
              "$BASE_REF" != [Dd][Ee][Vv][Ee][Ll][Oo][Pp] ]]; then
            snapshot="$RUNNER_TEMP/firecontroller-open-pulls.json"
            # A failed or incomplete provider read must never turn off full CI.
            if timeout 20s gh api --paginate --slurp "repos/$GITHUB_REPOSITORY/pulls?state=open&per_page=100" |
                jq -e 'if length > 0 and all(.[]; type == "array") then add else error("invalid pull list") end' > "$snapshot" &&
                selected="$(timeout 75s python3 tools/ci/stack-race-policy.py --event "$GITHUB_EVENT_PATH" --pulls "$snapshot" --repository "$GITHUB_REPOSITORY")" &&
                [[ "$selected" == scoped ]]; then
                policy=scoped
            fi
        fi
        printf 'policy=%s\n' "$policy" >> "$GITHUB_OUTPUT"
        ;;
    race)
        mode=full
        if [[ "$STACK_POLICY" == scoped ]]; then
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
