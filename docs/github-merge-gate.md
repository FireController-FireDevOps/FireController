# GitHub review merge gate

FireController can publish the GitHub commit status **FireController review gate** for an enrolled repository. Enable it with `fcd --merge-gate-config /absolute/private/path.json`. Publication runs alongside the native review workers and waits while restored provider access is fenced. The gate itself does not merge PRs; it tells the queue's merge control when [a waiting Merge press](review-workspace.md#a-merge-press-waits-out-a-recheck) can go ahead. It does not request reviews, retry Actions, edit branch protection, or require a GitHub merge queue.

## What the signal proves

- Required review lanes for the PR are finished or closed, with no pending review work, results, or obligations. Findings routed out of the PR, including unassigned routes, do not hold it ([B35](behaviour-register.md#b35-routing-a-finding-out-of-a-pr-releases-that-prs-merge-gate)). Lane completion is selected by PR number and carries forward when the head or base changes. GitHub applies its own review and mergeability rules.
- The gate evaluates queued PRs whose base is the configured default branch. For a stack, each PR becomes eligible once it is retargeted to the default branch.
- Native CI may come from the front PR's verified test merge or use the existing exact head fallback when that merge has no other results. A passing status requires a test merge against the independently verified current base. While GitHub still reports an attributable test merge against the previous base, that SHA receives a pending status, unless its content is provably the same as a merge on the current base: the previous and current base commits have the same tree and the head has the same single merge base with each, so a three-way merge has identical inputs. That happens when a stacked PR is retargeted onto the branch as its parent's merge commit lands there (#228, 23 Dec 2026). Such a merge is judged like the one on the current base, with no switch, because it is the same comparison. The proof holds for one exact current base, so the gate reads the base and proves the merge again just before it publishes, and holds the PR if the merge is no longer the same comparison or GitHub can't be read. It does the same for any PR whose CI could not be read and was passed by the coordinator. A project with `accept_previous_base` instead judges that exact merge as long as GitHub says the PR is mergeable and its head is unchanged: reviews and native CI must pass as usual, and the PR's head gets the same success. GitHub often keeps such a merge until the PR is pushed again, so without the switch every merge into the branch holds the other open PRs until each is updated and its CI reruns. Turn it on only where the branch rule does not require PRs to be up to date. As with that rule off, two PRs that pass alone can still break the branch together; the branch's own push CI catches that after the merge ([register](behaviour-register.md#the-merge-gate-can-pass-a-pr-on-githubs-test-merge-against-an-earlier-base)). GitHub keys the status by commit SHA and context. Front PRs that share that SHA share one result, which passes when each of their lane and CI results passes. An approved front PR also gets the same success on its head: a ruleset's required status is checked on the PR head when GitHub merges, so a success only on the test merge left the merge refused with the gate "expected" (#203, 20 Dec 2026). FireController records each head approval for the approved PR’s own head, base and configuration and revokes it if any of them changes. GitHub exposes the status by SHA and context, so another PR with the same head can see that success. This shared head status is not evidence that the other PR’s own review lanes or native CI passed; unlike the shared test-merge qualification above, head publication does not aggregate every PR that shares the head. GitHub also regenerates an unchanged PR's test merge under a new SHA every few minutes; the 30-second sweep notices and runs a full pass at once so the new commit gets its status. Red head statuses left by earlier builds are retired once to pending.
- The journal records the exact approvals before publication. A later pass revokes moved, retargeted, dequeued or newly blocked comparisons and requalifies journaled approvals after startup; an approval whose basis is unchanged stays published until that first pass re-proves or revokes it. A fresh status supersedes the older status on the same SHA/context. Controller data-directory ownership and one daemon per repository are required.
- Publication is asynchronous. GitHub can retain a previous green status between changes and successful reconciliation or while the provider or daemon is unavailable. GitHub evaluates SHA contexts independently of FireController policy revisions.

A pass uses one bounded open-PR page for each inventory, limits the proof phase to 90 seconds per project, and waits three minutes between cycles. Every 30 seconds between cycles, while any approval is published, a sweep rereads only the open-PR inventory and revokes approvals whose comparison changed, such as a force-pushed front PR. If one was revoked because the base branch moved, a full pass follows at once. While a recheck runs (ten minutes at most) or a merge waits, every wake-up is a full pass and they come every 20 seconds. When a finding is routed or settled, or review rounds or requests change, the gate at once rechecks its own review records for the front PRs, without a GitHub request, and runs a full pass only if a PR's review hold changed. So a new finding or an added review blocks a passing PR without waiting for the next cycle. The status turns only when that full pass finishes, so until then, usually seconds, GitHub still sees the old one. Settling the last finding, or finishing the reviews, lets it pass again the same way; auto-merge stays on throughout. Incomplete passes hold new approvals. The worker uses the configured native source reader and its quota controls. Manual `ci-assess` and `ci-wait` continue reporting their own branch-rule observations, which can include this gate once required.

A PR queued [by its author](review-execution.md#queueing-prs-by-author) with its review rounds still closed passes without review only once every commit on its current head is confirmed to come from that author. Until the commit check for that head succeeds, the gate reports `pending` ("its commits are being checked"). A failed or incomplete commit read keeps it pending; the gate never passes on an unknown ([B38](behaviour-register.md#b38-a-pr-queued-by-its-author-passes-unreviewed-only-on-the-authors-own-commits)).
Because a held PR has no gate status on its head, [CI waits](ci-wait.md) and readiness reads show the hold as `merge_gate_hold` beside the missing check.

When FireController review evidence holds a front PR, the GitHub status description names the PR and the specific reason in plain language. This also applies when the final proof recheck finds a hold. A failed evidence read gets a generic read-error message. A hold for CI names the check it waits for or that failed, where that is known: one still running, one GitHub has not found a machine for, or one that failed only because no machine ever took a job. Descriptions fit GitHub's 140-character limit and are shortened at a UTF-8 character boundary when needed.

The gate reports `pending` while it waits for required CI, review rounds, running reviews, review results, or an agent to settle a Hosted review with [findings that could not be read](review-execution.md#unread-hosted-reviews-hold-their-lane). It reports `failure` for a failed required CI check, an open finding routed to the PR or a source obligation, or a review configuration or policy error. A GitHub rule requiring this status blocks on either state. The gate confirms a blocking `pending` status before its first success on a comparison.

## When CI cannot be read

FireController sometimes cannot read a PR's required CI, for example when its reader refuses a reply from GitHub (`ci_read_failed`). The gate then holds every PR it affects, whatever GitHub shows. The project's [coordinator](project-roles.md) can let one PR through:

1. Open the PR's checks on GitHub and confirm that every required check passed on its newest commit.
2. Pass that commit with the `review_ci_pass` MCP tool or `fc reviews ci-pass --file /private/pass.json --key KEY`: `pull_number`, `head_sha` and a `reason` that says what was checked. The endpoint is `POST /api/v1/projects/{project_id}/reviews/ci-passes`.

The gate uses the pass on its next pass, within about three minutes, and says so in its status. Limits:

- It counts only while the CI is unreadable. A required check that was read and has failed, is still running or never reported holds the PR as usual, and an approval is withdrawn if CI becomes readable and red. A commit whose stored CI result is a failure is refused at once.
- It ends for good once FireController reads that commit's CI as failed, in the gate or in its regular PR checks. If the CI turns unreadable again later, the PR holds. After a rerun, passing CI counts as usual, and CI that cannot be read needs a new pass with a new key; the old key is refused with `ci_pass_ended`. FireController's own review gate status is not CI, so a gate that is red for open reviews neither ends a pass nor refuses one.
- It is for that one commit. A push needs a new pass.
- It never settles a review, a finding or any other review hold.
- GitHub must still offer a verified test merge, because that is where the status goes. GitHub's own required checks are untouched.

A pass is kept in `review_merge_ci_passes` with the worker, the reason and the time until a failure ends it (the events `review.merge_ci_passed` and `review.merge_ci_pass_withdrawn` stay), and opens a critical `ci_read_passed` [health issue](instance-health.md#detectors), which reaches the operators' phone. It clears when the PR closes, gets a new commit or its CI is read as failed.

## Configuration

Install a dedicated GitHub App on the selected repositories with **Commit statuses: Read and write**. The App publishes status. Source, executable review and GitHub Actions observation use the private native review catalog already configured for the project. Use owner-private regular files with absolute paths for the JSON config and PEM key. Give the App a unique identity and one daemon. When the configured repositories belong to different accounts, the App must be public so each account can install it, and each project names its account's installation in its own `installation_id`; a project without one uses the top-level `installation_id`. The daemon mints tokens only for the configured repository and installation pairs and refuses any other repository, so other accounts installing a public App gain nothing. Values below are examples.

```json
{
  "app_id": 12345,
  "installation_id": 67890,
  "private_key_file": "/var/lib/firecontroller/operator/merge-gate.pem",
  "projects": [
    {
      "project_id": "project_0123456789abcdef0123456789abcdef",
      "repository": "owner/repository",
      "repository_id": 24680,
      "installation_id": 67891,
      "default_branch": "main",
      "accept_previous_base": false,
      "native_checks": [
        { "context": "Test", "app_id": 15368 }
      ],
      "review_race": { "workflow": "ci.yml", "check": "Test" }
    }
  ]
}
```

Use the actual GitHub repository ID and canonical name, FireController project ID, default branch, and exact required native CI contexts. `accept_previous_base` is optional and off by default; see [what the signal proves](#what-the-signal-proves). Use their expected GitHub App IDs. An explicit zero permits an unrestricted source. Keep the list nonempty and omit FireController's own status. Review changes to this list alongside the CI workflow.

`review_race` is optional. With it, once every review on a PR has closed, the gate's held status starts with `Reviews closed.`, and when the named check is still missing on that exact merge the gate reruns the PR's completed run of the named workflow, at most twice per merge. The CI workflow reads that status to choose its full run ([review-closed race](../tools/ci/README.md#review-closed-race)). `check` must be one of `native_checks`. Put `base-<40 hex digits>`, the event's base commit, in the workflow's run name: GitHub can show a run with the PR's current base after the base moved, and the gate passes over a run whose name states another one. Older workflows without the marker still use the PR association. When no run matches, the gate logs the missing comparison and a timed-out merge asks for a push. The missed lookup costs no rerun. A failed run is not rerun.

On the reference Kubernetes host, stage both files owner-private for the controller user (UID 65532) in `operator-hosted-v1/` as `merge-gate.json` and `merge-gate.pem`. The JSON names the key at its pod path, `/operator/merge-gate.pem`. Turn the gate on with `python3 tools/deploy/deploy.py --merge-gate-mode enable`, which adds `--merge-gate-config /operator/merge-gate.json`. Later plain deploys keep it as it is and refuse when it is on and a staged file is missing. `--merge-gate-mode disable` removes the flag. Publishing the status changes nothing on GitHub until a branch rule requires it, so an enabled gate without a rule is report-only.

## Rollout and rollback

1. Qualify an isolated repository and an equivalent GitHub rule first. Confirm the App source, that a PR with no gate status is blocked, exact synthetic SHA precedence in GitHub's merge box, and the pending, success and failure transitions on the same comparison. Test force push, base advance, retargeting the next PR to the default branch, same head on two PRs, unresolved findings, queue removal and daemon restart. Keep the status advisory until qualification passes.
2. Deploy the daemon with private configuration and observe a controlled pass. Pin the expected App source for the new required status on the project's default branch and apply rules without unwanted bypass. Preserve human review, thread resolution and other protection. Keep the native CI contexts required alongside the gate. Each merge moves the next PR to the front, which needs fresh proof. Treat develop rollout as a separate decision.
3. Retain the existing branch protections while investigating an unavailable controller. When retiring the feature, verify replacement rules and settle published approvals before removing daemon configuration, the journal or the App installation. A restored datastore does not reconcile previously published GitHub status state.

[GitHub commit statuses](https://docs.github.com/en/rest/commits/statuses) · [Required status checks and test-merge precedence](https://docs.github.com/en/pull-requests/how-tos/merge-and-close-pull-requests/troubleshooting-required-status-checks) · [Required status check rules](https://docs.github.com/en/repositories/configuring-branches-and-merges-in-your-repository/managing-rulesets/available-rules-for-rulesets)
