---
name: firecontroller-review-health-check
description: Coordinator only. Use when a user asks whether a PR's FireController review rounds or lanes are still worth running, whether its reviews are converging or noisy, or why a PR keeps getting findings. Not for running reviews or fixing findings; those use firecontroller-reviews.
---

# Review health check

1. For each PR, record its current head SHA. Read the actual finding text of every round since the last substantive push and at least the last three available rounds in each lane, without counting overlaps twice. Record the reviewed head SHA for each round and report exact current-head coverage separately by lane. If the reviewed head is unavailable, report it as unknown. Do not use older-head rounds as evidence that the current head was reviewed, or judge from counts alone.
2. Tag each finding by origin (original code, or code added by an earlier fix commit) and outcome: fixed, deferred, rejected, open (undecided or accepted without fix proof), or routed out. Report the two open states separately; a routed finding does not count as a fix on its source PR.
3. Per lane, report fixed findings divided by all findings read from that lane, including open and routed findings. Report the share as not applicable if there were no findings. Describe the trend in distinct confirmed issues: fixed, accepted without fix proof, deferred, and routed out as valid. Use the latest adjudication; an unadjudicated incoming route is not an additional confirmed issue. Count repeated reports of the same issue once in the trend, but show recurrence, severity and new themes separately. Keep deferred and routed findings separate from fixes. Keep undecided findings visible without treating them as confirmed; unresolved findings can make convergence uncertain.
4. Group the findings into themes. Flag any theme seen in 2 or more rounds, and say whether fix commits are driving it.
5. For each repeating theme, propose the root-cause fix that would stop it: a shared helper instead of duplicated logic, a pinning test, a written scope or known-limitation note so repeats can be declined, reviewer path instructions for context outside the diff, or CI wiring so the tests the PR ships actually run.
6. Report per PR: a lane table (rounds; fixed, deferred, rejected, open-undecided, open-awaiting-fix and routed; fixed share; share from fix commits; trend), then themes, then proposed fixes, then decisions for the user with your recommendation.
7. This diagnostic does not authorize edits. Make clearly technical root-cause fixes only if you both own the PR's fixes and have existing authorization for that work; otherwise propose them. Bring scope decisions to the user.
8. Recommend continuing, reducing or stopping further rounds when the evidence supports it, and explain why. How many rounds to run is the user’s call. A recommendation does not authorize changing round limits, thresholds, review controls or any other settings.
