#!/usr/bin/env bash
# Fast format checks on the files a push changes: gofmt, Prettier and
# markdownlint (the whole-tree link check stays in make docs-check, ~7 s). Run by .githooks/pre-push and `make pre-push-check`;
# develop went red from unformatted pushes twice on 19 Dec 2026.
# Usage: pre-push-check.sh [BASE]   (default: the merge base with origin/develop)
set -euo pipefail
settings="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)/local_check_settings.py"
cd "$(git rev-parse --show-toplevel)"
if ! base=$(python3 "$settings" format-base -- "${1:-}" 2>/dev/null); then
    echo 'pre-push: no merge base with origin/develop; fetch origin develop or specify BASE explicitly' >&2
    exit 1
fi
# NUL-separated paths preserve whitespace and non-ASCII file names. Check
# git's exit status before reading the list so an invalid base cannot pass.
paths=$(mktemp)
trap 'rm -f "$paths"' EXIT
git diff --name-only -z --diff-filter=ACMRT "$base" HEAD > "$paths"
if [[ -z "${PRE_PUSH_COMMITTED:-}" ]]; then
    git diff --name-only -z --diff-filter=ACMRT HEAD >> "$paths"
fi
files=()
while IFS= read -r -d '' f; do
    files+=("$f")
done < "$paths"
if [[ -n "${PRE_PUSH_COMMITTED:-}" ]]; then
    # A push sends HEAD, but the checks read the checkout. Refuse when a pushed
    # file differs from HEAD in the index or working tree, or a staged-only
    # mistake passes on the reformatted checkout (develop went red, 19 Dec 2026).
    if [[ ${files[0]+present} ]] && ! { git --literal-pathspecs diff --quiet HEAD -- "${files[@]}" && git --literal-pathspecs diff --cached --quiet HEAD -- "${files[@]}"; }; then
        echo 'pre-push: pushed files differ from the checkout; commit (or restore) these first, so the checks see what is pushed:' >&2
        { git --literal-pathspecs diff --name-only HEAD -- "${files[@]}"; git --literal-pathspecs diff --cached --name-only HEAD -- "${files[@]}"; } | sort -u >&2
        exit 1
    fi
fi
# The hook keeps the ordinary checkout's pushed-file cleanliness guard, then
# runs its actual formatters in the exact private committed checkout.
if [[ -n "${PRE_PUSH_COMMITTED:-}" && -n "${PRE_PUSH_CHECKOUT_ONLY:-}" ]]; then
    exit 0
fi
# Bash 3.2 treats empty arrays as unset under nounset. Test index zero
# and expand only a populated array; filenames remain separately quoted.
go_files=() web_files=() md_files=()
for f in ${files[@]+"${files[@]}"}; do
    [[ -f "$f" && ! -L "$f" ]] || continue
    case "$f" in
        *.go) go_files+=("./$f") ;;
        webapp/src/*.ts | webapp/src/*.tsx | webapp/src/*.css | webapp/snapshot/*.tsx | webapp/demo/*.tsx | webapp/demo/*.ts | webapp/demo/*.css) web_files+=("./${f#webapp/}") ;;
    esac
    # markdownlint-cli2 otherwise treats brackets and other glob syntax as
    # patterns, even if the exact filename exists. Its colon prefix is literal.
    [[ "$f" == *.md ]] && md_files+=(":./$f")
done
status=0
if [[ ${go_files[0]+present} ]]; then
    gofmt=${GOFMT:-$(command -v gofmt || { command -v go >/dev/null && echo "$(go env GOROOT)/bin/gofmt"; } || true)}
    if [[ -z "$gofmt" ]]; then
        echo 'gofmt: not found (put Go on PATH or set GOFMT); Go files were not checked' >&2
        exit 1
    fi
    unformatted=$("$gofmt" -l "${go_files[@]}")
    if [[ -n "$unformatted" ]]; then
        printf 'gofmt: run gofmt -w on:\n%s\n' "$unformatted" >&2
        status=1
    fi
fi
if [[ ${web_files[0]+present} ]]; then
    if [[ -x webapp/node_modules/.bin/prettier ]]; then
        if ! (cd webapp && node_modules/.bin/prettier --check --log-level warn "${web_files[@]}"); then
            printf 'prettier: run (cd webapp && node_modules/.bin/prettier --write' >&2
            printf ' %q' "${web_files[@]}" >&2
            printf ')\n' >&2
            status=1
        fi
    else
        echo 'prettier: webapp/node_modules is missing (npm --prefix webapp ci); webapp files were not checked' >&2
        status=1
    fi
fi
if [[ ${md_files[0]+present} ]]; then
    if [[ -x node_modules/.bin/markdownlint-cli2 ]]; then
        node_modules/.bin/markdownlint-cli2 "${md_files[@]}" >/dev/null 2>&1 || {
            node_modules/.bin/markdownlint-cli2 "${md_files[@]}" >&2 || true
            status=1
        }
    else
        echo 'markdownlint: node_modules is missing (npm ci); Markdown files were not checked' >&2
        status=1
    fi
fi
exit $status
