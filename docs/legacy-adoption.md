# Legacy controller adoption

Prepared coordination and project-map imports are retired; their retained records and backup validation remain. Native backup restore and schema upgrade are not legacy-controller conversion.

## Selected completed review history

Use the current [review history contract](review-import.md#additive-mixed-producer-transfer)
for the separately registered bounded preview/apply workflow. Imported review
history is display evidence, not native captured review credit or current
control settings. Do not infer missing source actors, findings or proof.
Separate [carried review-rule adoption](review-round-controls.md#carried-rule-adoption)
requires its own verified evidence. Full-data recovery and worker resume are separate cutover boundaries.

## Retained imported records

Imported jobs, checkpoints, messages and map entries remain ordinary retained records. Their original import source identities, provenance and historical attribution remain stored. Ordinary message reads still identify explicitly imported messages with `historical_import: true`, distinguishing administrator-supplied sender attribution from an authenticated native send. Missing markers do not attest a native send.

The former coordination import interface no longer creates batches or replays apply receipts. Imported ownership and messages did not manufacture native assignment or send events. An old retained resync marker still requires the [snapshot and ownership reconciliation procedure](message-events.md#snapshot-and-replay). Ordinary authorized inbox and job reads remain available; the import neither acknowledges messages nor grants additional authority.

[Backup inspection and restore](backups.md) continue to validate retained provenance and physical schema. The separately supported review import remains as described above.
