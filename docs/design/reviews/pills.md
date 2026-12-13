# Reading a PR row

## Invariants

- **UNTESTED** A running review pill never disappears, even after local abandonment or PR closure.
- **TESTED** Closing the lane on an open PR leaves a started attempt visible. [“keeps a pill for every started attempt, even without a lane hold or with the round closed”](../../../webapp/src/review-three-line-pill.test.tsx)
- **TESTED** A new head alone does not hide an issued attempt in the row. [“keeps an already-started review visible after head movement”](../../../webapp/src/review-queue-presentation.test.tsx)
- **TESTED** A stale result cannot displace the active attempt. [“never lets a stale completion replace an active attempt with matching source identity”](../../../webapp/src/review-three-line-pill.test.tsx)

## From request to result

Each lane shows its current wait or remaining rounds alongside recent reviews. **Queued**, **Checking limits**, quota waits and preparation belong to the lane. These can clear without creating a pill. Once the attempt reaches the sending stage, it gets a slot ahead of history.

| Pill | What it tells you |
| --- | --- |
| Sending, Confirming, Requested | The request is being sent or awaits start evidence. A confirmed Hosted trigger stays visible when the scheduled observer takes over. |
| Running | A CLI process started or FireController saw CodeRabbit activity for this attempt. The last observation can age. |
| Needs attention, Import failed | The outcome is uncertain or a finished review lacks a verified inventory. Open the detail before attempting recovery. |
| Adjudicating, Closed with PR | Findings await decisions, or the PR closed with decisions outstanding. |
| Fixes due · N | Decisions are in. N accepted findings still need proof. |
| Finished, Reviewed | Finished means no current fixes remain on the run. Reviewed means the fix inventory is unavailable. |
| Incomplete, Status unknown | The result lacks complete attribution or coverage, or the state of retained partial findings is unknown. |

The three counts are **found / accepted / routed**. Question marks mean unknown. Elapsed time uses observed start evidence where available. A request time or estimated start is labelled separately. Imported GitHub results can have a publication time without a known start.

The matching result replaces the attempt. A failed or never-started attempt can leave just a stop reason in the detail. Older results move out of the visible slots as history grows or the window narrows. Open the PR history for those results. A pill alone never proves [round credit](rounds.md).

## Where visibility breaks

**VIOLATION** (fix in progress). Abandoning a confirmed Hosted request releases the local reservation even though CodeRabbit may continue. Cancellation removes the live pill without a result. See `internal/reviewexec/ended_settlement.go:35–44` and `webapp/src/review-workspace.tsx:2131–2135,2185–2188`.

**VIOLATION**. Merging or closing the PR switches the row to history. An unresolved attempt can become **Past attempt** while the provider is still running. See `webapp/src/review-workspace.tsx:999,2185–2188` and `webapp/src/review-attempt-status.ts:209–216`.

A [moved-head recovery decision](stack.md#where-recovery-breaks) can also end the underlying attempt. A **Parent changed** label on its own does not explain the loss. See [browser behaviour](../../browser-experience.md) and [B07](../../behaviour-register.md#b07-every-unfinished-review-attempt-keeps-a-pill).
