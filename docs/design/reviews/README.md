# Review design

## Invariants

- **UNTESTED** A running review pill never disappears. Only failed attempts, requests that never started or evidence that a reported start never happened can justify removing it. See [visibility gaps](pills.md#where-visibility-breaks).
- **UNTESTED** A push or stack change never discards a running or finished review. A finished review counts toward taper regardless of stack alignment. See [recovery gaps](stack.md#where-recovery-breaks).
- **UNTESTED** The merge gate equals the queue view for the same PR and comparison. See [where the two disagree](merge-gate.md#where-the-two-disagree).

These are end-to-end rules. **TESTED** on the pages below links to a named test in its source file for the stated case. **UNTESTED** means the full rule lacks that proof. **VIOLATION** identifies a path through the current code that breaks the rule.

## Follow one PR

| Question | Start here |
| --- | --- |
| Why did a later PR start first? | [Queue and lanes](queue-and-lanes.md) |
| Has CodeRabbit actually started? When can it be asked again? | [Hosted and CLI](coderabbit.md) |
| What does a pill mean? Can it go away? | [Reading the PR row](pills.md) |
| How many more reviews does this PR need? | [Rounds and taper](rounds.md) |
| What survives a push, restack, retarget or fold? | [Stack changes](stack.md) |
| Why is GitHub holding the merge? | [Merge gate](merge-gate.md) |

A PR can finish discovery while accepted fixes are outstanding. It can also keep all its review credit through a push while GitHub is still testing the new comparison. Read the two lanes, the remaining obligations and the current CI result together.

[Design decisions D07, D08, D14, D17 and D18](../../decisions.md) explain the split between stored progress and fresh checks. The [behaviour register](../../behaviour-register.md) records individual decisions. [Review orchestration](../../reviews.md) owns policy.
