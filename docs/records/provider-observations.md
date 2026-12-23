# Provider observation boundary: historical diagnostic design

This record describes the historical diagnostic design associated with the [Provider observation boundary](../provider-observations.md) contract. It reports intended qualification constraints, not executed checks or results. Executed qualification results are not available in this record.

## Validation boundary

### Natural metadata compatibility qualification

The later integrated `--lifecycle-metadata-qualification` diagnostic was designed to default off
and to be mutually exclusive with metadata batching. This source revision does not register that
daemon flag; the following describes the historical qualification boundary, not an activation
instruction. The diagnostic samples at most one naturally due two-PR cohort per
account per process, retaining the existing project/account reservation. Event
hints and existing CI subscribers do not initiate the sample. The actual bound
provider credential, read admission and shared quota apply. The sample has a
15-second aggregate deadline and at most five transport requests: two individual
REST observations, one paired GraphQL query, then two individual REST observations.
All normalized pull and repository fields must agree; movement or disagreement is
inconclusive. The log contains only a process-local account bucket, state and
transport count, not repository identity or provider payloads.

Diagnostic observations never publish source facts or grant CI freshness. After a
successful or inconclusive comparison, both PRs still take ordinary fresh
individual observation paths, including their binding and hint checks. Provider
errors retain ordinary account cooldown and stop the cohort. A later cohort is
ordinary, not another diagnostic attempt. This mode temporarily adds requests; it
is compatibility evidence, not a quota-saving feature or permission to activate
batching. Live results and deployment qualification remain separate.
