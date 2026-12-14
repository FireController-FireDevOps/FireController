# Database Retention

The daemon runs bounded maintenance using the shared backup phase lease. Set `--backup-phase-lease` with the managed backup schedule to use the same private, preprovisioned lease for backup and maintenance. The default pass interval is six hours. Set `--retention-interval=0` to disable maintenance or `--retention-dry-run` to count eligible rows. Provider-held restores leave the lane inactive. Dry-run counts eligible rows against capture releases already recorded, not releases a live pass might record before pruning.

`--retention-review-history` and `--retention-job-history` select the history horizons, both thirty days by default. `--retention-diagnostics` defaults to fourteen days. `--retention-review-internals` defaults to ninety days and applies to eligible raw Hosted observations after both the pull and attempt finish.

A completed Hosted review keeps its latest observation and the capture that produced its evidence. Superseded polling captures can be released after seventy-two hours. A finished attempt retains its remaining captures for thirty days after its last transition. A pending continuation or an unread open-review hold can keep the underlying capture beyond that horizon. Release rows commit before file removal and allow a later pass to resume interrupted cleanup.

A pruned Hosted journal keeps its original positions. Cleanup only removes a leading prefix whose capture files were released, and it retains evidence, findings, the latest observation and any continuation capture. The prune row records the last removed position. Backup inspection verifies each release and prune before admitting the corresponding missing artifact or prefix.
