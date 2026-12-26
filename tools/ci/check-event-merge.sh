#!/usr/bin/env bash
# A pull_request run must test the recorded PR head against the recorded base.
# GitHub can keep an older test merge after a PR's base moves; that merge is
# accepted only when it is provably the same comparison: its base parent has
# the same tree as the recorded base, and the head has the same single merge
# base with both, so a three-way merge has identical inputs. See
# tools/ci/README.md#rerun-ci-on-base-change.
#
# Environment: GITHUB_SHA (the event merge commit, checked out), PR_BASE_SHA
# and PR_HEAD_SHA.
set -euo pipefail

sha='^[0-9a-f]{40}$'
fail() {
  echo 'The event merge commit does not match the recorded PR base and head; use a fresh PR event.' >&2
  exit 1
}

[[ "$GITHUB_SHA" =~ $sha && "$PR_BASE_SHA" =~ $sha && "$PR_HEAD_SHA" =~ $sha ]] || fail
# Raw commit headers retain the parents even for a shallow checkout.
commit="$(git cat-file commit "$GITHUB_SHA")"
mapfile -t parents < <(awk '/^$/ {exit} /^parent / {print $2}' <<<"$commit")
if [ "${#parents[@]}" != 2 ] || [ "${parents[1]}" != "$PR_HEAD_SHA" ] || ! [[ "${parents[0]}" =~ $sha ]]; then
  fail
fi
old="${parents[0]}"
[ "$old" = "$PR_BASE_SHA" ] && exit 0
[ "$old" != "$PR_HEAD_SHA" ] || fail

# GitHub's compare names one merge base even when crossed merges leave several,
# so Git answers from the full history. The checkout is shallow: fetch the
# commits alone, without files, into a throwaway repository. The checkout keeps
# no login, so this works only while the repository is public; in a private one
# the fetch fails and the merge is refused.
history="$(mktemp -d)" || fail
trap 'rm -rf "$history"' EXIT
origin="$(git remote get-url origin)" || fail
git init -q --bare "$history" || fail
timeout 60s git -C "$history" fetch -q --no-tags --filter=tree:0 "$origin" "$old" "$PR_BASE_SHA" "$PR_HEAD_SHA" || fail
[ "$(git -C "$history" rev-parse --is-shallow-repository)" = false ] || fail
old_tree="$(git -C "$history" log -1 --format=%T "$old")" || fail
base_tree="$(git -C "$history" log -1 --format=%T "$PR_BASE_SHA")" || fail
old_merge_bases="$(git -C "$history" merge-base --all "$old" "$PR_HEAD_SHA")" || fail
base_merge_bases="$(git -C "$history" merge-base --all "$PR_BASE_SHA" "$PR_HEAD_SHA")" || fail
# Several merge bases are several lines, which the single-SHA pattern refuses.
if [[ "$old_tree" =~ $sha && "$old_merge_bases" =~ $sha ]] &&
   [ "$old_tree" = "$base_tree" ] && [ "$old_merge_bases" = "$base_merge_bases" ]; then
  echo "GitHub's test merge is on $old, which has the same content as the PR base $PR_BASE_SHA; it is the same comparison."
  exit 0
fi
fail
