# Legacy controller adoption

## Implementation status

The offline legacy migration utility and source converter were removed after
the one installation finished adopting. This checkout retains coordination
import storage and backup validation, but its daemon does not register the
coordination import routes. It does not ship an `fc import` command group or
legacy source converter. Native backup restore and schema upgrade are not
legacy-controller conversion.

Separate, guarded [prepared review history import](review-import.md) and
[carried review-rule adoption](review-round-controls.md#carried-rule-adoption)
remain available. Neither restores all prior job history or grants native
review credit. Full-data recovery and worker resume are separate cutover
boundaries.

The complete [historical donor adoption contract](https://github.com/FireController-FireDevOps/FireController/blob/61b501b1c5a3d5cffe3a6996a0588eca085c2782/docs/legacy-adoption.md)
describes the original workflow and source checkpoints, not commands
supported by this checkout.

## Selected job snapshot import

Historical selected snapshots retained stable source identities, original
revisions and explicitly mapped workers and checkpoints. They did not
reconstruct full prior job histories or infer missing attribution. There is
no registered coordination import action for these batches in this checkout.

## Selected message import

Historical selected messages retained original bodies, sender/recipient
mappings, handling state and reply provenance without replaying delivery
events. A sealed export is not a native import request. This checkout does
not register message-import preview or apply.

## Selected completed review history

Use the current [review history contract](review-import.md#additive-mixed-producer-transfer)
for the separately registered bounded preview/apply workflow. Imported review
history is display evidence, not native captured review credit or current
control settings. Do not infer missing source actors, findings or proof.
Historical legacy source-specific preparation is not supplied here.

## Proof records

The [legacy adoption proof records](records/legacy-adoption.md) describe
executed historical qualification at their named checkpoints. They do not
prove a retired converter or unregistered endpoint is available in this
checkout.
