# Shared CI scheduling

GitHub groups ordinary CI by event and full ref. A newer source event replaces ordinary queued or running CI for the same PR. Ready-for-review events have a separate group so a draft promotion can qualify the exact revision without cancelling an in-flight ordinary check on the same PR. A push to `main` or `develop` lets the running push finish and replaces any pending push for that branch. Active jobs use GitHub's hosted capacity.

## Publish a prepared stack

When a restack and its intended fixes are ready locally, combine them before publishing. Push the final head of each changed branch once. Check that no Hosted review is active on a branch you intend to update. List the prepared local branches in parent-to-child order. A new change can be published as soon as it is ready.

```sh
git fetch origin
python3 tools/ci/publish-stack.py origin stack/parent stack/child
python3 tools/ci/publish-stack.py --push origin stack/parent stack/child
```

The first command using the helper prints the pinned push. The `--push` form publishes changed heads in one atomic Git transaction. The helper checks the ancestry of the actual commits for each fast-forward and for each child against its preceding prepared parent. Exact leases protect the refs Git updates, and a rejected update aborts the entire push. Git may omit a listed parent whose prepared head already matches the remote. If your child depends on that parent staying current, coordinate with other publishers to keep it stable through the push. If the remote moved, fetch it and reassess the prepared stack before retrying. Use the normal merge path for `main` and `develop`.

Each changed PR still receives its own CI for the exact comparison. Batching avoids publishing intermediate heads when the final edits are available together. It adds no wait to CI dispatch.

## Concurrency

Jobs share no repository-wide lanes. Runs for different PRs and push branches can run concurrently, and a job is eligible to start once its prerequisites finish and its own condition lets it run, subject to GitHub's hosted runner limits (account-wide, with a separate macOS limit). [GitHub concurrency guidance](https://docs.github.com/en/actions/how-tos/write-workflows/choose-when-workflows-run/control-workflow-concurrency)

From 7 November to 12 December 2026 every job held one of twenty fixed lanes (`firecontroller-ci-slot-0` to `-19`), capping this repository at twenty concurrent jobs. Fixed assignment made a job wait for the same lane in another run while runners sat free, and the stack PRs and `main` queued behind each other's lanes. Ben removed the cap on `develop` (fecf7ef1f) and this workflow follows.

An ordinary ready PR uses full qualification, including a ready middle-stack PR. The Go planner still models reduced scopes, but the production selector does not delegate a ready comparison to a descendant. Exact same-comparison proof reuse and the separate draft and documentation modes still apply. The full workflow has eighteen jobs. The full path runs the selector, twelve Go race shards, source and browser checks, packaged qualification, Windows and macOS smoke, and the final gate. The [Go planner](README.md) owns race coverage and timing refresh. The protected `validate` check retains its name, exact event revision and success criteria.

Reduced draft or documentation-only stack comparisons report `stack-validate`. This keeps a reduced result on a PR head from satisfying protected branch rules after a retarget.

## Local verification

`make ci-selection-check` checks the actual job inventory, the workflow supersession group, the absence of shared lanes and the validation gate, and models same-ref replacement. Its local Git fixture checks prepared stack publication and atomic refusal when a destination has moved. The fixtures do not measure GitHub dispatch, runner availability or cancellation timing.
