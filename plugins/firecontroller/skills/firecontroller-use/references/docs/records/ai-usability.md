# AI Usability: proof records

Executed proof, QA and validation records moved out of the [AI Usability](../ai-usability.md) contract. They describe what was checked at the time and are not part of the contract.

## Blocked provider collection and coordination

A separate check used clean packaged runtime `923bf9c4a14517f85ceb7dc9a5739fbac318ef44` with one synthetic project and two workers. The actual CLI queued history collection in the daemon, while an owned loopback provider held its second review page closed. Four concurrent send/read lanes and four quiet typed-client waits continued during five seconds of blocked provider I/O. Twelve HTTP message creations and twelve selected inbox reads completed without errors; send p95/maximum was 14.94 ms and read p95/maximum was 6.45 ms. The four waits returned their selected quiet timeouts normally. Every message remained unseen and unacknowledged.

## Packaged coordination calibration

A bounded Linux/WSL check used actual packaged `fc` and `fcd`, 32 explicitly bound worker profiles across two projects, at most 16 concurrent CLI processes and eight SSE streams. The short workload delivered 128 messages and events, with no unexpected errors, timeouts or overloads. Reads left all messages unseen and unacknowledged; 32 original-key replays added no durable effects. Cross-project access and another worker’s cursor were rejected.

| Measurement | p50 | p95 | Maximum |
| --- | --- | --- | --- |
| Fresh message send, 128 calls | 24.2 ms | 35.4 ms | 47.1 ms |
| Exact-key replay, 32 calls | 10.2 ms | 16.8 ms | 17.8 ms |
| Inbox list, 160 calls | 10.0 ms | 20.0 ms | 29.6 ms |
| Stream delivery from sender invocation, 32 observed deliveries | 22.3 ms | 34.9 ms | 45.6 ms |

CLI timings include subprocess startup, profile validation and the API identity handshake. Stream timing starts at sender invocation rather than the precise commit. The burst took 0.447 seconds; it does not establish sustained throughput, saturation, remote latency or model-visible delivery. Provider workers were disabled, with two controlled setup repository lookups and zero provider calls during the workload. Review interference, actual model sessions/token cost, browser behavior and multi-replica operation were not measured by this check.

## Harness corrections

The initial private harness incorrectly required HTTP 200 for creation responses that correctly returned 201. Its failed result and raw samples were preserved; after that assertion alone was corrected, one authorized fresh workload passed. Source and supplied binaries stayed unchanged, six controlled provider GETs reached only the owned fixture, and cleanup left no owned processes. Finite timings measure direct loopback HTTP, not CLI startup or model-visible delivery. This small sample proves coordination continued during blocked collection I/O; it does not establish native-review interference, cross-project fairness, sustained throughput or fleet capacity.
