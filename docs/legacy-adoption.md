# Legacy controller adoption

## Implementation status

The offline legacy migration utility and its source converter were removed on 12 Dec 2026 after the one installation finished adopting. The guarded native import of prepared jobs, checkpoints and messages, and the prepared project-map import, were each used once, on 20 October 2026, and have been removed too. [What they stored](#imported-records) stays. The review paths remain, because open obligations are live data. [Operational review adoption](review-round-controls.md#prepared-operational-adoption) carries remaining limits and original taper state separately from native captured credit. The offline source-helper adapter accepts an explicitly supplied canonical effective-history frame. A separate optional source-owner acquisition command binds sealed source state and captures, audits canonical obligations and confines Git proof writes to an owned scratch clone; neither command establishes a durable source-writer fence. Focused SQLite/HTTP/client and backup proof is recorded at the owners; the combined packaged conversion/application results and their source checkpoints are recorded in the [executed adoption proof](records/legacy-adoption.md#executed-message-and-operational-adoption-proof). Notes, updates, checklists and full prior job histories remain outside the selected path. The prepared review import retains its separate guarded application path. Native backup restore/schema upgrade does not convert a legacy controller. A selected paused-source hosted load has qualified coordination and project content, completed display history, a complete source-owner carried frame, native controls/holds and distinct authenticated worker bindings. Full-data recovery and worker resume remain separate cutover boundaries.

## Imported records

Imported jobs, checkpoints, messages and map entries are ordinary records and can be edited like any other. An imported job starts at native revision 1 under the reserved `imported-history` attribution, which means its original author is unavailable. Source keys, original text, source digests and the import actor and time stay in the `coordination_import_*` and `project_map_import_*` tables. No command, tool or route reads or writes those tables any more.

Ordinary inbox, outbox, snapshot, conversation, message and delivery reads still add `historical_import: true` to each imported message, because its sender was supplied by an administrator rather than authenticated when sent. Clients keep the marker and show these senders differently. Its absence, including on older servers, does not prove a native send. [Retention](database-retention.md) never deletes a conversation that holds an imported message.

Each job whose first revision records `imported-history` must retain its own source mapping, even after later edits or when the same batch also included messages. Backups carry the import records unchanged, and inspection and restore still [check them in full](backups.md#retained-acquisition-captures).

## Selected completed review history

The optional source-specific `prepare_source_reviews.py` prepares explicitly selected completed, finalized review runs and their known findings from a sealed export. It produces a bounded [additive review transfer](review-import.md#additive-mixed-producer-transfer), independently of effective round-control preparation. A canonical policy frame is not a display-history export: it does not contain finding text, individual decisions or fix proof.

The operator supplies the trusted source package, sealed snapshot, explicit run IDs and offline PR metadata. Loading that package executes trusted source code; the converter never discovers an installation, contacts GitHub or uses credentials. The declared repository identity and PR metadata are operator-supplied facts bound into private provenance, rather than newly verified provider observations. Native preview checks the destination identity and retained metadata before application.

Selected runs retain their source identities, channel, reviewer, scope, genuine completion times and known finding text. Where the source retains original finalized counts, those remain distinct from later effective count corrections. Otherwise the converter preserves canonical exported counts and records that original finalization counts are unavailable; it does not reconstruct them from decision times. Effective source decisions and supported fixes retain their original actors, reasons, times and proof; private provenance preserves correction details. Where later corrections differ from original counts, a coverage note makes that distinction visible without rewriting either fact. Missing or unrepresentable selected facts refuse preparation rather than being shortened or invented. A run declares complete finding coverage only when the retained findings match its exported count. Every transferred PR declares partial coverage.

Attempts, raw captures and receiving-route ledger history stay in the private source archive. They are not required to display the selected runs and findings, and the omissions remain explicit. This import creates neither native captured review credit nor current control settings, and does not resolve old obligations. Effective controls still use their separate settled source-owner acquisition and adoption path. Imported text remains inert data.

The destination's ordinary administrator transfer preview/apply remains the authority for admissibility and conflict handling.

## Proof records

Executed proof, QA and validation records for this contract are in [records/legacy-adoption.md](records/legacy-adoption.md).
