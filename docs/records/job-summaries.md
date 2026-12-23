# Job Summaries: proof records

Executed proof, QA and validation records moved out of the [Job Summaries](../job-summaries.md) contract. They describe what was checked at the time and are not part of the contract.

## Historical delivery status

At the broader integrated donor checkpoint, the API, typed client, CLI, MCP and private browser implemented an optional summary attached to a job. This checkout supports the API and bound CLI summary commands, not the donor MCP summary read and replacement tools; see the [current contract](../job-summaries.md#agent-commands). Matching installed clients at that checkpoint exposed the feature, and enabled publications pinned exact retained revisions wherever a summary was selected. Focused normal/race checks cover guarded writes, history, scope, retry and output bounds. Actual linked-publication preview found an older client equality bug that rejected a valid normalized manifest; source `f7aa1b2a3036b27aa6c711fc95c67b9780c1c852` fixes it, with actual client and CLI preview/apply/replay regression proof plus focused normal/race/vet checks. At that historical checkpoint the updated CLI and MCP adapter were installed; the daemon bytes were unchanged. The [delivery tracker](../delivery.md) records broader qualification boundaries; it does not identify an installed job-summary recovery run or its tested revision.
