#!/usr/bin/env bash
set -euo pipefail

case "${1:-}" in
    topology)
        policy=full
        if [[ "$GITHUB_EVENT_NAME" == pull_request && "$SAME_REPOSITORY" == true &&
              -n "$BASE_REF" && "$BASE_REF" != main && "$BASE_REF" != develop ]]; then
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
        # A stack comparison that a ready descendant fully qualifies runs no race:
        # the descendant's full run covers its code. See tools/ci/scheduling.md.
        mode=full
        if [[ "$STACK_POLICY" == scoped ]]; then
            mode=light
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
