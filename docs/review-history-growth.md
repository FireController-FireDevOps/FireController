# Retained Review History

## Storage and authority

A project's review history has no lifetime run or attempt ceiling. Each operation remains bounded, and individual imports retain their request, record and text limits. Retaining more history never grants review coverage, allowance or merge authority. The [review workspace](review-workspace.md) owns HTTP reads and observation input; [native execution](review-execution.md) owns trusted publication and capture authority.

Immutable typed bodies hold PR, run, finding, attempt and retirement versions. Snapshot membership intervals select visibility and catalog position independently of those bodies. Each snapshot links an immutable Delivery queue version. The linked order determines Delivery membership for that snapshot, while report-only pulls can remain visible in retained history. An unchanged body is reused across snapshots; an updated decision or fix creates a new version. Historical snapshot reads cannot join to a mutable latest decision. Original project, producer and source identities remain stable. Imported producer names do not create native journal or capture authority.

Current references, aggregate counters, attempt ordering and run ordering advance in the same transaction as the workspace pointer, receipt and event. Native writes stage only touched records and derive compact summaries from indexed candidates. Their previous compact summaries are checked against the indexed winners before replacement. Full startup and backup validation check the complete reference/cache graph; ordinary writes do not claim to detect damage confined to a nonwinning cache row. Derived caches never replace authoritative source evidence.

Current pull versions store up to 4096 bytes of canonical display metadata. A diff update on the same comparison preserves the branch identity used by queue topology. Readers and [backup checks](backups.md#storage-schema) apply the same bound as the table, including to historical versions.

## Bounded additive writes

[Prepared additive transfer](review-import.md#additive-mixed-producer-transfer) retains omitted history and preserves each original producer separately from transfer provenance. Exact replay, immutable identity and native-journal/capture authority remain protected. [Selected queue edits](review-workspace.md#selected-queue-edits) maintain metadata, relative ordering, explicit retirement and reactivation after a complete-observation document no longer fits. Both paths advance the existing immutable history/current references atomically; they add no schema or provider execution.

[Automatic external Hosted discovery](github-observation.md#external-hosted-history) appends provider-owned results without native attempts or review credit. Exact native reconciliation changes current membership only after a complete matching native replacement is available; original external snapshots and findings remain retained.

## Reads and growth

Queue and PR detail contain bounded summaries: three recent runs, one latest attempt per channel, aggregate retained run/attempt totals and completed-run counts per channel. Completed-channel counts exclude failed, cancelled and unfinished run records; they include completed unfinalized reviews and therefore do not establish final counts or current coverage. Native publication and preparation do not count the lifetime archive to decide whether another bounded operation fits.

Run and attempt archives use explicit newest-first pages tied to a retained snapshot. Attempt identities include their original producer. PR detail never embeds the lifetime attempt archive. The browser opens one attempt page when its archive is expanded and requests another only through explicit pagination. Cached pages survive collapse and expansion. Individual run detail still loads findings deliberately. Signed cursors remain project, filter and snapshot bound.

When the active-queue projection is enabled, the active queue pages an indexed eligibility projection of the selected retained snapshot. It checks each returned row and the lookahead against that snapshot's historical pull facts; it does not reconstruct the full queue to return a page. The projection is derived from authoritative membership and retained pull facts and changes in the same transaction as the owning snapshot. Backup validation verifies the bundle’s SHA-256 manifest and checks exact eligibility for every readable snapshot. Advancing the retention floor makes older links unreadable immediately. When invoked at an established floor, the bounded collector detaches those links and collects unreachable projection rows over restartable transactions. No production maintenance workflow invokes this collector yet. Startup checks the current projection when installed. Backup inspection accepts the current projection or a database where it is absent.

[Public review windows](public-site.md#bounded-review-windows) independently bound CLI and Hosted summaries and mark omitted older rounds. They do not delete private history or imply exhaustive coverage.

## Startup and backup integrity

Startup directly creates the current retained-review schema for a new store. For an installed store, it validates the current layout and checks retained references, topology and size-completion evidence before serving. The activity and run-order projections are validated against retained facts. An earlier stamped review history is refused.

Backup inspection is read-only. It checks exact supported table/view/index definitions, grouped foreign keys, interval ordering and overlap, owning PR visibility, current-reference completeness, derived counters/order and optional metadata/attempt reasons. Missing parents, foreign-project references, forged caches and malformed historical metadata refuse before restore writes. Restore preserves retained snapshots while rotating instance/signing identity, so predecessor credentials and signed cursors are invalid; newly authorized reads can resume from the same retained snapshot.

## Focused proof

The [startup tests](../internal/reviews/history_migration_test.go) exercise refusal of corrupt current references without modifying stored schema or history. [Native growth tests](../internal/reviews/history_native_growth_test.go) retain hundreds of mixed original-producer records through actual preview/apply, independently retain native-seeded growth, and publish new native work without duplicating unchanged finding bodies or imposing a lifetime cap. [Projection tests](../internal/reviewexec/attempt_projection_capacity_test.go) exercise actual controlled driver completion beyond former caps and preserve rollback and reservations. [Backup tests](../internal/backup/history_inventory_test.go) create, inspect, restore and activate canonical retained history, and refuse rehashed schema/reference corruption. These controlled checks do not establish live provider behavior, deployment or fleet capacity.

Interval checks use ordered overlap and owner-visibility boundary scans, so repeated publications do not require comparing every prior pair of intervals.

## Comparing retained planning decisions

Run `fc reviews decision-compare --channel cli --pr 17 --older-sequence 21 --newer-sequence 47` (optionally `--limit N` up to 100). It reads one bounded history page ending at the requested newer sequence. The typed client uses `page.ComparePull(pull, beforeSequence, afterSequence)` to compare two explicitly selected sequences in that page. The project binding identifies the repository context; the report preserves the project, channel, source sequences and original timestamps, rather than claiming an independent repository lookup or a fresh planning pass.

A missing sequence is unavailable in the supplied page. Its absence does not establish whether the decision was deleted or is outside that page. Added and removed mean the pull’s candidate appeared or disappeared **in those two recorded candidate lists**, not in the live queue. Candidate reason, outcome, head and blocking pull are distinct changes. An exact comparison never substitutes a nearby sequence or fills in unrecorded candidates. Both rows come from the same returned page; comparing different requests is not implied. No provider query or state change is involved in comparison.
