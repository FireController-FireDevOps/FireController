# Worker contact and attached clients: proof records

This page records planned verification for [Worker contact and attached clients](../worker-presence.md), not evidence of execution. See that page's [implementation status](../worker-presence.md#implementation-status) for reported results.

## Focused proof

The following is the focused proof plan. Prove independent projects and principals, browser exclusion, invalid and duplicate connection headers, old clients without a header, overlapping requests from one client, simultaneous distinct clients, cancellation, quiet wait lifetime, revocation, restart and bounded-capacity behavior. Verify that requests, presence reads and long waits leave durable state and message acknowledgment unchanged. The browser must handle unknown/incomplete contact, pause/job-state independence, visibility and project switches, late responses, authorization failure and cancellation. Packaged client/server proof must demonstrate contact during a real quiet wait without adding model-visible heartbeat output.
