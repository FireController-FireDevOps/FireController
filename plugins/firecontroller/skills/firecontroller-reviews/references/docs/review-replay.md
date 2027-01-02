# Review replay

**In short:** CodeRabbit changes how it writes its comments every few days, and a reader that no longer understands them loses findings or stalls a lane. FireController therefore runs real recorded exchanges through every new build, twice: CI runs a small set of scrubbed recordings, and each deploy reads the live service's own retained captures with the new build before anything live changes.

## Deploy check

A deploy already migrates a private copy of the live database with the new binary ([deploy steps](releases.md)). On that copy it also runs `fcd replay-reviews`, which reads the captures the service retained over the last 14 days with the new build: every Hosted poll of a review, the last poll of each allowance question, and every CLI result. It contacts no provider, only reads the live capture files, and changes nothing in the live service.

The outcome of each capture is compared with what the last deployed build read from the same capture. The deploy stops, with the live service unchanged, when the new build:

- crashes on a capture, or no longer reads a review or allowance answer it read before;
- loses a finding or its severity, or reports less coverage;
- reads a different allowance answer, a shorter cooldown, or an answer where there was none;
- calls a review complete before all its findings were posted;
- no longer recognises CodeRabbit's in-progress notice; or
- doesn't read the findings the live service has imported since the last deploy.

Reading more than before is reported and never stops a deploy. Findings pair by CodeRabbit's own key, then its fingerprint, then by file and line, so a reworded title, or raw text that a later build reads properly, isn't a loss.

It also runs this build's readers of GitHub Actions jobs and runs, checks, check suites and statuses over the replies the live service last got from GitHub (its [conditional cache](https://github.com/FireController-FireDevOps/FireController/blob/f7b1c72244575f10cb239f372e77652a9c6fa04e/internal/reviewprovider/conditional_persist.go)), without asking GitHub anything. These readers are strict, so one field of an unexpected type loses a PR's whole CI result: on 23 Dec 2026 a null `runner_id` on skipped jobs did, and every made-up test reply had a number there. The replies change between deploys, so each kind of reply is compared as a whole: the deploy stops when the new build refuses any reply of a kind the last deployed build could read in full. A refused list of several pages doesn't count, because its pages can come from different moments. The log's `saved_replies` is how many were read.

GitHub sometimes records a failed Actions job and its check finishing before they started. Replay can read a completed failure from either endpoint when both timestamps parse, even if they are reversed. Both the ordinary and diagnostic job readers allow this only during replay. It still checks every row, identity, duplicate and page count. A success with reversed times still stops replay. A readable failure gives no CI credit. [Required checks and test-merge selection](review-ci.md) still refuse a failed check with reversed times when it can affect the decision.

When the change is intended, rerun with `--accept-review-replay`; that build's reading becomes the new comparison. The same flag passes a replay that couldn't finish. `--recover-crashloop` never waits on this check. The results live in `/var/lib/firecontroller/predeploy-replay/` and hold only IDs, states and hashes; `deployed.json` moves forward only after a rollout is verified. The first deploy with no `deployed.json` records it and compares nothing.

The replay shares the host with the live controller, so it runs in its own `systemd-run` scope with the lowest CPU and disk weight, at most half a core and 1 GB, one capture at a time, and stops after two minutes. It reads how each review and allowance question ended first, then the polls in between, newest first, so running out of time costs only in-between polls. The deploy log gives `endings_seconds`, how long the endings took, `skipped` and how many of those were `skipped_polls`. When the two differ, some endings weren't checked: the log line then has `incomplete`, which says so and how many. Raise `REPLAY_BUDGET_SECONDS` in `tools/deploy/deploy_host.py` when that happens. A skipped capture keeps its last known reading for a later deploy. `nice` is not enough here: the controller runs in another cgroup, which `nice` doesn't protect.

## Recordings in CI

[`internal/reviewruntime/testdata/replay/`](https://github.com/FireController-FireDevOps/FireController/blob/f7b1c72244575f10cb239f372e77652a9c6fa04e/internal/reviewruntime/testdata/replay) holds past exchanges that once broke something. `TestRecordedReviewsReplay` runs each through the ordinary Hosted driver on a fake clock: allowance question, baseline, review request, then one recovery pass at each recorded poll. The whole course, the findings and the coverage limits must end as recorded. Recordings keep covering an old layout after the live captures holding it are released.

A recording holds no review text. The recorder keeps CodeRabbit's own template lines, its markup, line numbers, and the phrases and marker names the reader looks for, and replaces every other word, commit, ID and name with a made-up one. The same word always gets the same replacement within a recording. `words.txt` lists every real word the recordings keep; `TestRecordedReviewsHoldNoReviewedText` fails on any other.

### Add a recording

1. On a private copy of the database and captures, away from the live host, export the attempt:

   ```bash
   python3 -I tools/review-replay/export.py --database COPY.sqlite --data-dir COPY_DATA --out PRIVATE_DIR review_attempt_...
   ```

2. Record it:

   ```bash
   FC_REPLAY_EXPORT=PRIVATE_DIR/review_attempt_... FC_REPLAY_NAME=short-name FC_REPLAY_NOTE="What this exchange once broke" \
     go test ./internal/reviewruntime -run TestRecordReviewReplay -v
   ```

   It refuses an exchange that doesn't replay as the live review ended, or that ends differently once scrubbed. When a later fix makes it end better than the live review did, set `FC_REPLAY_ENDS` to the ending it prints.

3. Read the recording and the words it added to `words.txt`, then delete the private export.
4. Undo the fix locally and check that the recording fails.

### Check a reader fix against many reviews

Copy the newest capture of each recent review off the live host, then read them all with the old and the new code in a scratch test and compare. Reading a capture alone, without its baseline, gives false warnings about unconfirmed finding counts; check those against the stored evidence.

## Limits

- The deploy check sees only layouts CodeRabbit has already used. The first review in a new layout still arrives unread; add it as a recording with its fix.
- It reads stored captures and saved CI replies, so it doesn't cover posting, webhooks, or GitHub replies of other kinds.
- The recordings cover Hosted reviews. CLI results are covered by the deploy check only.
