---
name: firecontroller-review-health-check
description: Coordinator only. Use when a user asks whether a PR's FireController review rounds or lanes are still worth running, whether its reviews are converging or noisy, or why a PR keeps getting findings. Not for running reviews or fixing findings; those use firecontroller-reviews.
---

# Review health check

1. For each PR in question, read the actual finding text of every round since the last substantive push, and at least the last 3 rounds. Don't judge from counts.
2. Tag each finding by origin (original code, or code added by an earlier fix commit) and by outcome (fixed, deferred or rejected).
3. Per lane, report the fixed share and the trend. Converging means fixed findings and their severity are falling with no new themes. Still finding real issues means fixed findings in new themes or of high severity.
4. Group the findings into themes. Flag any theme seen in 2 or more rounds, and say whether fix commits are driving it.
5. For each repeating theme, propose the root-cause fix that would stop it: a shared helper instead of duplicated logic, a pinning test, a written scope or known-limitation note so repeats can be declined, reviewer path instructions for context outside the diff, or CI wiring so the tests the PR ships actually run.
6. Report per PR: a lane table (rounds; fixed, deferred and rejected; share from fix commits; trend), then themes, then proposed fixes, then decisions for the user with your recommendation.
7. This diagnostic does not authorize edits. Make clearly technical root-cause fixes only if you both own the PR's fixes and have existing authorization for that work; otherwise propose them. Bring scope decisions to the user.
8. How many rounds to run is the user's call. Report the trends neutrally and never recommend fewer rounds.
