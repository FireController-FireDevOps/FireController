#!/usr/bin/env bash
# A pull_request run must test the recorded PR head against the recorded base.
# GitHub can keep an older test merge after a PR's base moves; that merge is
# accepted only when it is provably the same comparison: its base parent has
# the same tree as the recorded base, and the head has the same unique merge
# base with both, so a three-way merge has identical inputs. See
# tools/ci/README.md#rerun-ci-on-base-change.
#
# Environment: GITHUB_SHA (the event merge commit, checked out), PR_BASE_SHA,
# PR_HEAD_SHA, GH_REPO and GH_TOKEN.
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

# One commit per page keeps the body small; the base commit and merge base
# do not depend on the page.
compare() {
  timeout 20s gh api "repos/$GH_REPO/compare/$1...$PR_HEAD_SHA?per_page=1" \
    --jq '[.base_commit.sha, .base_commit.commit.tree.sha, .merge_base_commit.sha] | join(" ")'
}
old_facts="$(compare "$old")" || fail
base_facts="$(compare "$PR_BASE_SHA")" || fail
read -r old_sha old_tree old_merge_base <<<"$old_facts"
read -r base_sha base_tree base_merge_base <<<"$base_facts"
if [ "$old_sha" = "$old" ] && [ "$base_sha" = "$PR_BASE_SHA" ] &&
   [[ "$old_tree" =~ $sha && "$old_merge_base" =~ $sha ]] &&
   [ "$old_tree" = "$base_tree" ] && [ "$old_merge_base" = "$base_merge_base" ]; then
  # Compare exposes only one merge base, not the complete set. A head that
  # is itself that base is uniquely ancestral to both base commits. Otherwise
  # require complete local history and check *all* merge bases with Git.
  if [ "$old_merge_base" != "$PR_HEAD_SHA" ]; then
    shallow="$(git rev-parse --is-shallow-repository)" || fail
    [ "$shallow" = false ] || fail
    old_bases="$(timeout 20s git --no-replace-objects merge-base --all "$old" "$PR_HEAD_SHA")" || fail
    new_bases="$(timeout 20s git --no-replace-objects merge-base --all "$PR_BASE_SHA" "$PR_HEAD_SHA")" || fail
    [ "$old_bases" = "$old_merge_base" ] && [ "$new_bases" = "$base_merge_base" ] || fail
  fi
  echo "GitHub's test merge is on $old, which has the same content as the PR base $PR_BASE_SHA; it is the same comparison."
  exit 0
fi
fail
