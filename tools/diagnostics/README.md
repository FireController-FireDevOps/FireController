# FireController diagnostics

## Authenticated browser health

Run this check from a host that can reach the Controller independently:

```sh
python3 tools/diagnostics/browser_health.py \
  --origin https://controller.example.net \
  --instance-id "$CONTROLLER_INSTANCE_ID" \
  --project-id "$CONTROLLER_PROJECT_ID" \
  --token-file /absolute/path/to/project-read.token
```

Use an existing dedicated project read credential in an owner-only regular file. The probe checks process health and readiness, gets up to 20 active PRs, reads their progress with the browser's query options, and checks event delivery with a complete project-event page containing events, or an empty initial page followed by an idle heartbeat. An empty queue skips round progress and still checks event delivery.

The command prints compact JSON stage results and exits nonzero on failure. Finite requests have a five-second limit and the stream has a 25-second limit. Scheduled monitoring should alert after consecutive failures and close the alert after recovery. The bearer probe covers the authenticated API and event transport. Browser JavaScript and cookie renewal need a browser check.

## Offline SQLite storage inventory

`python3 tools/diagnostics/sqlite_storage.py --offline-snapshot /absolute/path/snapshot.sqlite` reports per-table/index page allocation, payload and unused bytes, plus database page/freelist totals. Use only an existing quiescent offline snapshot. This command does not create a backup or copy the database; do not point it at the live service database. No production inventory is established by the synthetic tests.

The immutable read-only connection creates no journals or shared-memory files. Existing WAL, SHM or journal sidecars refuse inspection rather than silently ignoring changes; symlinks and observed source changes also refuse. Keep the snapshot immutable for the whole invocation: stat checks do not replace custody against concurrent writers. Object names are included; row values and SQL definitions are not. Treat output as private operator data.

Inspection has a five-second default SQLite progress deadline, at most thirty seconds, and at most 1,024 reported objects. A report requires SQLite’s main-database quick check to validate physical structure, including the freelist, within that same deadline. This is not a full relational integrity check. The output limit does not bound the aggregate or structural scans or impose a hard memory cap; use external memory/process limits for large or untrusted snapshots. Unsupported `dbstat`, interruption, corrupt input or incomplete evidence reports unavailable and exits nonzero, never partial success. The SQLite progress deadline cannot interrupt an operating-system disk read; use normal external process limits for an unresponsive filesystem. No checkpoints, VACUUM, row deletion, retention changes, deployment or background schedule are performed. Free pages and unused bytes are measurements, not authority or advice to delete data. Filesystem allocation, live WAL growth and semantic retention remain separate parts of the broad disk/database investigation.

Run `python3 -m unittest discover -s tools/diagnostics` for synthetic accounting, read-only conservation, sidecar refusal, deadline, object-budget and changed-source tests.

### Table and index attribution

The offline SQLite report includes each object's owning table and type, plus `tables` ranked by total allocated table-and-index bytes. Explicit and SQLite-generated indexes are charged to their actual schema owner, rather than guessed from their names. Table pages and index pages stay separate; free pages are not assigned to tables. `unattributed_bytes` reports any dbstat objects without a recognized table/index mapping. `metadata_pages` and `metadata_bytes` report the residual pages excluded by dbstat, such as auto-vacuum pointer-map pages, separately from free pages and `unattributed_bytes`; inspection checks that the residual agrees with SQLite’s layout rules and refuses a complete report if the totals disagree or if reserved page space leaves the pointer-map page count ambiguous. Trigger definitions, SQL and row values are never returned. Names remain private operator metadata.

This makes a dominant database producer visible without creating another database copy or changing retention. It does not identify expendable records, imply histories/receipts may be deleted, or measure live growth. WITHOUT ROWID tables retain SQLite's actual page attribution. Existing snapshot custody, deadline, output-budget and memory caveats still apply.

## Tests missing from develop

`tools/diagnostics/tests-not-on-develop.py` lists tests that a stack slice adds and `origin/develop` does not have. Run it after `git fetch origin`:

```sh
python3 tools/diagnostics/tests-not-on-develop.py origin/main SLICE_HEAD NEXT_SLICE_HEAD
```

Each head is compared with the merge base shared with the preceding ref. A linear stack makes that the preceding head. With no arguments it lists every test on `origin/main` that `develop` lacks. The script compares literal test names across the tree. It skips comments, examples in strings and JSX markup, including expressions inside JSX. It can miss dynamically registered tests and collapses duplicate names. Check the assertions yourself. Two tests with the same name may cover different cases, and the report cannot identify a fix that has no test. It is a prompt to look, not a gate.
