# Job Progress History

[Unified job state](job-state.md) owns current progress and the one normal update operation. Default reads contain the current progress record; older progress requires an explicit `jobs progress-history` / `job_progress_history` read. Agents do not choose between narrative updates and checkpoints or maintain both.

Schema-eight migration converts earlier checkpoint and narrative records into the canonical progress archive, retaining original source records for historical inspection. Those source archives are not another current-state authority or everyday write interface.

Current clients record progress using the normal job PATCH. The legacy `POST /checkpoints` and `POST /updates` routes have been removed, including exact receipt replay through those routes. Authorized historical reads remain available at `GET /checkpoints`, `GET /checkpoints/latest` and `GET /updates`. The removal does not change receipt recovery for supported mutations.

## Proof records

Executed proof, QA and validation records for this contract are in [records/job-checkpoints.md](records/job-checkpoints.md).
