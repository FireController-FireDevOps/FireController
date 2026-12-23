# Legacy controller adoption

The daemon retains coordination import storage and backup validation. Native backup restore and schema upgrade are not legacy-controller conversion.

## Selected completed review history

Use the current [review history contract](review-import.md#additive-mixed-producer-transfer)
for the separately registered bounded preview/apply workflow. Imported review
history is display evidence, not native captured review credit or current
control settings. Do not infer missing source actors, findings or proof.
Separate [carried review-rule adoption](review-round-controls.md#carried-rule-adoption)
requires its own verified evidence. Full-data recovery and worker resume are separate cutover boundaries.

## Selected native coordination history

An importing administrator with an explicit worker binding can prepare one owner-private strict JSON batch containing selected jobs, their checkpoints and explicitly mapped messages. Keep the original batch bytes; do not invent actors, workers, historical evidence or conversation links. Use local help for argument syntax. The state command returns the current import revision; preview reads the destination and returns counts and a bound fingerprint without applying the batch. Apply requires the same file, fingerprint and original mutation key. An uncertain apply result is recovered by exact replay rather than a new key. A changed batch or stale preview requires a fresh preview. This workflow is additive; it does not resume source processes or create authority absent from the selected facts.

### Handoff of active imported work

Before applying a batch that carries a non-completed job assigned to a destination worker or an unacknowledged message addressed to one, identify the affected destination workers from the prepared batch and plan an explicit handoff. After the apply receipt is confirmed, including when recovered by exact-key replay, check which imported work still requires attention using the receipt mappings and current destination records. Arrange a handoff with each affected worker through an existing authorized coordination channel and retain any outstanding handoff with the project coordinator until the worker has reconciled its current work. A worker who is paused or unavailable remains an outstanding handoff; importing does not authorize resuming or waking that worker against its current controls.

The import receipt confirms retained records, not notification delivery. Import writes a project change marker and can require native inbox replay to take a new snapshot, but it does not manufacture historical send or assignment events. Neither [Remote MCP worker attention](remote-mcp.md#events) nor an already approved [Codex wake binding](worker-wake.md) receives an automatic wake for this imported work; exact apply replay does not create one either. Do not reapply with a new key or change wake approval to obtain delivery.

Each receiving worker uses its own destination binding to read its current inbox and assigned jobs, following all pages (`fc inbox list --unacknowledged` and `fc jobs assigned`, or MCP `inbox_list` and `jobs_assigned`). Native assignment-replay consumers should follow the [snapshot and ownership reconciliation procedure](message-events.md#snapshot-and-replay). The handoff prompts those ordinary reads: it does not acknowledge imported messages, activate parked work, resume source processes or grant additional authority.
