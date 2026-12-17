# Operator artifact retention

`artifact_retention.py` is an opt-in, bounded Linux helper for redundant operator files, not a general backup, database, capture, image, repository or directory collector. It defaults to dry-run. Nothing is installed or scheduled automatically. Existing unclassified historical directories are not enrolled by age or name.

The installation owns one existing lock shared by every producer, consumer and cleanup invocation. Cleanup takes it exclusively. Readers, launches, reference changes and writers of both the enrolled artifact and recovery copy must participate, so a reference cannot appear after inventory and before removal. Without that integration the utility must remain dry-run. Run in the host process/mount namespace with permission to inventory processes; an incomplete permission inventory refuses collection. This includes file-backed mappings whose descriptors have already closed: Linux `map_files` links are inventoried alongside open descriptors. Inability to inspect those mappings refuses collection rather than assuming the file has no consumer. These observations supplement the cooperating lease contract; they do not establish persistent exclusivity against unmanaged processes. Persistent service references that are not currently open must be excluded from enrollment by the operator. A cleanup manifest is private operator state, never provider-controlled input.

Each enrolled file specifies `path`, `recovery_path`, `sha256`, `revision`, `kind` (`build` or `rehearsal-copy`), `terminal: true` and an `expires_at` Unix timestamp between zero and 253402300799 (9999-12-31T23:59:59Z). A digest must contain 64 lowercase hexadecimal characters. Paths are relative to the explicitly selected canonical root. Both complete files must match the recorded SHA-256 before removal. The recovery file cannot itself be enrolled for deletion. Missing recovery, changed content, symlinks and path escapes refuse collection. Directories are never deleted. Unique historical snapshots, canonical data, private credentials, managed/offsite stores and durable receipts must not be enrolled.

The command requires the actual current revision and a distinct verified usable rollback revision; both are retained irrespective of age. This is an explicit deployment-owner input, not a guess from directory timestamps. Preserve matching helper binaries and restore prerequisites for both releases. Removing older unique data still requires its own approved disposition; this helper deliberately cannot authorize that removal.

Limits are proportional to actual data: at most 1,024 manifest entries and one MiB of manifest, 64 KiB streaming hash buffers, and one GiB of aggregate source-plus-recovery verification per invocation by default. An otherwise eligible pair that fits the entire budget but not the remainder of this invocation is marked `verification_budget`; it can wait for another invocation. A pair that cannot fit even by itself is marked `pair_exceeds_verification_budget`. Raise the manual collector's `--max-verify-bytes` for such a pair or leave it unenrolled. There is no unbounded catch-up loop. `--min-free-bytes` reports an alert but never expands deletion scope. Configure the site's own reserve; Kubernetes eviction/reclaim settings are not a universal Controller disk requirement. The JSON result gives actual filesystem headroom in `free_bytes`, verified bytes and file dispositions. `removed_attributed_allocated_bytes` estimates the allocated bytes attributed to removed files with one link; it is not reclaimed-space measurement. Reflinked or otherwise shared extents can remain allocated after unlinking.

Use `--apply` only after validating the enrollment and producer-lock contract. Keep compact result receipts outside enrolled paths. Schedule and byte/age budgets belong to the installation; a future deployment producer should enroll temporary copies as part of its terminal receipt, preserving current and previous release recovery. This implementation has not been installed on a production node.

## Managed operation workflow

`artifact_operation.py --root ROOT --lock-file EXISTING_LOCK --manifest ENROLLMENT -- COMMAND...` holds the exclusive lease throughout the foreground producer. An exit-zero process with no remaining process-group descendants issues a new private terminal receipt. The enrollment includes a unique top-level `workflow_receipt` filename. The receipt binds the exact enrollment bytes, canonical root, existing lock inode and the file identity observed for each enrolled path while the producer lease is still held. A missing file or a later replacement is never collectible under that receipt, even when its bytes match. Legacy receipts without file identity remain inspectable but cannot authorize deletion. New receipts require a private local Linux filesystem supporting anonymous staging (`O_TMPFILE`), a no-overwrite link and directory sync; publication refuses if those operations are unavailable. A failed publication does not authorize cleanup. Failed operations, changed enrollment, existing receipts and background descendants do not receive a terminal receipt. Commands must not daemonize, escape the process group or launch external asynchronous work; such workflows cannot be enrolled. Use bounded producer commands with their existing runtime limits.

All later artifact consumers must use `artifact_operation.py --root ROOT --lock-file EXISTING_LOCK --consumer -- COMMAND...`, which holds a shared lease and cannot create terminal receipts. The command’s standard output goes to standard error so the wrapper’s standard output carries only its JSON response. The command inherits the lease descriptor, identified by `FC_ARTIFACT_LEASE_FD`, so killing the wrapper does not release the lease while its direct command remains alive. Commands that spawn descendants must explicitly preserve that descriptor in every descendant that can outlive its parent; commands without that audited property are not eligible for this workflow. The collector requires the corresponding verified terminal receipt and exclusive lease before applying. Thus newly managed workflows have concrete producer/consumer entry points, rather than merely a comment recommending a lock. Manual legacy workflows and service-referenced files remain outside automatic enrollment until their consumers are migrated. The manifest and receipts must stay operator-owned and unavailable to provider workers; the helper is not an authorization boundary against the trusted operator forging its own state.

These tools do not install any service or timer. Before separately qualifying an installation, verify its producer and consumer call sites use the same lease.

Run tests with `python3 -m unittest discover -s tools/deploy -p 'test_artifact_*.py'`.

## Zero-copy producer custody before enrollment

Use `artifact_operation.py --root ROOT --lock-file EXISTING_LOCK --producer-only -- COMMAND...` to adopt the existing exclusive producer lease without enrolling any output. This mode rejects a manifest and cannot be combined with `--consumer`. It returns `producer_finished_unenrolled` only when the foreground command succeeds and leaves no process-group descendants; it never issues a cleanup terminal receipt. Failure preserves existing outputs for inspection. A lease alone does not prove recovery or make a file eligible for collection.

For an existing image-preparation pipeline, the owner can wrap its current foreground image producer and synchronous local containerd import in this mode, leaving the original archive path and bytes unchanged. The producer, its child image builder and every local content-read/import/tag/inspection subprocess must preserve the descriptor using `lease_subprocess_options(required=True, expected_mode="WRITE")` from `artifact_operation.py`. The helper refuses a genuine shared lease at those producer boundaries; downstream reader-only forwarding can require `expected_mode="READ"`. Combine its returned `pass_fds` tuple with any existing deployment-lock descriptors rather than replacing them. Install both this helper and `artifact_retention.py` beside the prepared callsite; isolated Python entry points need an explicit trusted helper import path. Missing or invalid inherited custody fails before child dispatch. All later local archive readers still require the shared consumer wrapper. Remote asynchronous work and persistent image/service references are not made collectible by a completed local import.

This adoption adds no archive copy, no enrollment, no collector, no new timer and no claimed disk savings. Preserve the installation's deployment lock, immutable image/source guards, headroom checks and external time/memory/process-group supervision. The optional artifact lease does not replace them or reserve space against unrelated writers. Archive recovery, producer/consumer installation and any eventual disposal policy remain separate proofs before enabling cleanup.

`test_artifact_unenrolled.py` verifies zero-copy output, manifest/mode refusal, failure preservation, required-descriptor validation and a real nested subprocess handoff. Killing the outer wrapper leaves the nested importer holding the same lease inode until it finishes; no terminal cleanup receipt appears. This is local custody proof, not live containerd, deployment or recovery qualification.

## Read-only custody inspection

Run `python3 tools/deploy/artifact_schedule.py --config PRIVATE_JSON --lock-file EXISTING_LOCK` to check one enrolled operation. Despite the filename, the wrapper does not install or invoke a scheduler, has no results-directory option, and writes only its report to stdout. It accepts absent or false `apply`, rejects true `apply`, and obtains the existing lease nonblockingly before checking the private configuration. This does not issue a terminal receipt or approve cleanup.

The owner-private JSON configuration takes canonical absolute `root` and `manifest` paths, the distinct verified `current_revision` and `verified_rollback_revision`, a finite `valid_until` no more than 24 hours ahead, and optional `max_verify_bytes` and `min_free_bytes` budgets. A busy lease, malformed or stale state, and unsafe paths fail closed. Exit 2 reports insufficient headroom and still makes no changes.

### Concrete enrollment sequence

Apply additionally requires the adjacent `<receipt>.committed` witness, bound to the exact receipt bytes and inode. The wrapper creates this witness only after receipt publication and directory sync have succeeded; apply also syncs the witness directory before unlinking. A receipt without a matching witness, including an older receipt or a receipt left by failed publication, can be inspected but cannot authorize cleanup. Inspect and reconcile the original operation rather than minting a witness from the residual file or rerunning the producer automatically. The receipt and witness are not an atomic pair.


1. Select a bounded reproducible **local copy operation**, for example copying an already hash-verified build artifact to a temporary rehearsal input. Retain the independent verified recovery file. Exclude original/unique archives, canonical backups and any file serving a persistent or remote consumer.
2. Under the existing exclusive lease, prepare a new immutable enrollment manifest before starting the operation. Bind the exact planned relative source/recovery paths, expected recovery SHA-256, full source revision, expiry, supported kind and a new unique top-level `workflow_receipt`. The producer must reproduce the planned bytes. Do not invent terminal receipts for old or failed operations.
3. Execute that actual foreground copy operation through `artifact_operation.py --manifest ...` under the same lease. Its successful termination creates the bound terminal receipt. A failure or surviving process-group child produces no receipt. Every subsequent local consumer uses `--consumer` and preserves the inherited descriptor through all descendants. Commands that escape this contract cannot be enrolled.
4. While holding the lease, point the collector's private configuration at this completed enrollment and freshly verified protected revisions. Keep `apply: false` first. Finish writing and close the private configuration, then release the configuration lease before invoking the inspector. The inspector obtains its own lease before reading that configuration. Verify the exact candidates, retained current/rollback files, independent recovery copies and active-reference exclusions. The collector itself rechecks receipt/hash/protection evidence every time.
5. After the responsible deployment owner separately qualifies and authorizes that exact enrollment, the manual collector can apply its own guarded operation. The read-only inspector never applies collections. A later operation needs its own bound enrollment/receipt; selecting it does not retire earlier unique records.

Standard output is one compact JSON report containing counts by disposition and reason, byte totals, and the headroom alert, never private filenames or exception text. A successful inspection exits 0, or 2 if the headroom alert is set. Lock contention, invalid custody, or invalid input emits a generic refusal and exits 1. The inspector writes no result files and does not rotate or retain reports. For per-file dispositions, invoke the separate `artifact_retention.py` collector in its default dry-run mode.

Production integration is not part of this package. A later integration must qualify the actual audited copy/consumer callsites, protected release custody, a dry-run and separately authorized exact enrollment.

### Existing lease ownership

Every producer and collector opens the same pre-existing canonical absolute lease path. Symlink leaves or ancestors, nonregular files (including FIFOs), a different effective owner, and group/world-writable leases are refused before commands or collection. The collector also revalidates the opened lease before reading enrollment. Lock identity remains bound into the terminal receipt. The root and every ancestor directory must be controlled by the trusted installation operator and unavailable for replacement by provider workers or other untrusted users. These checks do not claim protection against a hostile same-UID operator replacing directory entries or deliberately unlocking inherited descriptors. Never unlink or replace the lease during deployment; changing its inode invalidates existing receipts and breaks cooperating custody.

### Local custody checks and qualification boundary

The artifact tests above separately check terminal receipts bound to manifest bytes
and lock identity, child-held custody, dry-run retention, and removal of a verified
redundant copy while preserving its recovery copy. The combined copy/consumer/apply
qualification is not part of this checkout. Host-wide reference inspection, audited
real callsites and an owner's dry-run are still required; these tests do not establish
remote, Kubernetes or production proof.

### Migration rehearsal is not automatically an equivalent copy

A successful consumer may legitimately mutate its input. In particular, the current
release-specific migration rehearsal opens the copied SQLite database and runs schema
initializers. Logical row preservation does not establish byte equality with the
pre-rehearsal recovery file. A terminal copy receipt and successful consumer exit do
not override the collector's independent source/recovery hash comparison.

The SQLite consumer regression runs a real schema change on a copied database,
preserves the original row, and verifies that fresh replay yields the same logical
proof. It preserves the source and outputs and does not invoke the collector. The
collector's separate source/recovery hash check rejects changed output. Do not enroll
changed rehearsal output using its pre-rehearsal hash,
refresh that hash to hide the mismatch, or claim the remote rehearsal participates in
the local lease workflow. Actual adoption requires a repository-owned, audited local
call site and a separately verified equivalent recovery artifact, or a separately
reviewed disposal policy for changed derived data. Neither is supplied by this proof.

### Host-local rehearsal provenance prototype

`rehearsal_operation.py` is a separate non-deleting operation entry point. Run it on the same Linux host and in the same process/mount namespace as its existing private lease and the foreground runner. It verifies a standalone immutable snapshot and exact runner hashes, creates a new private operation directory, copies the source, and invokes the real runner using `--data-dir` and `--report` while retaining the exclusive lease. The runner inherits the lease descriptor; all descendants must preserve it and must not escape their process group. A killed wrapper therefore does not release custody while its cooperating child remains alive. The runner is trusted installation code, not a sandboxed provider command. The default foreground mode does not support systemd dispatch, remote SSH dispatch or daemonizing consumers. The separately selected supervised mode below has an explicit host-local handoff; it never forwards a lease over SSH.

A terminal receipt is issued only after foreground success with no surviving process-group descendants, exact bounded schema-proof report, unchanged source and runner hashes, no SQLite sidecars, and a verified output hash. Every attempt has a new operation identity. Existing directories, interrupted attempts and old receipts are never adopted. Failure retains its copy and start record without a terminal receipt. Source, runner, lease and their trusted ancestor paths are outside the operation root; all writers and later consumers must use the same existing lease. A standalone snapshot must already have passed the backup owner's full inspection. The operation does not inspect backup bundles or authorize a restore or deployment.

While the wrapper is alive, the default foreground deadline is 180 seconds, never more than ten minutes; output streams are discarded rather than publishing private failure text. Wrapper death is not a hard aggregate deadline: a surviving child deliberately retains the inherited lease, and may keep it indefinitely. The installation must enforce an external process-group or control-group deadline, terminate surviving consumers and verify custody before recovery; this prototype does not install that supervisor. The one-MiB report bound and input/output size checks bound validation. Before copying, free space must cover the configured maximum database size plus report budget and reserve. This is admission accounting, not a filesystem quota or protection against unrelated writers or a runner that temporarily expands beyond its eventual output. A live adopter must retain the existing process/filesystem resource controls and qualify actual peak usage. Failed or timed-out runs are not cleaned automatically.

Recovery means repeating the exact pinned runner on a new copy of the preserved source. The real SQLite fixture mutates physical bytes, then independently repeats the operation from the original source and verifies the same logical table proof and retained original row. Receipts explicitly state `byte_equivalent_recovery: false` and `kind: replayable-rehearsal-not-enrolled`. They are not the terminal receipts accepted by the equivalent-copy collector, and no deletion eligibility follows from this proof. Current and rollback release files, source recovery files, and all outputs remain untouched. A different derived-output disposal policy would require its own reviewed implementation and authorized adoption, not a changed hash or a broader existing collector.

This establishes a repository-owned local entry point and synthetic recovery/custody proof only. Its receipt publication requires the same private local filesystem support described above. The existing remote deployment wrapper has not been switched to it, no timer or enrollment has been enabled, and no historical operation is eligible because this utility exists. Actual remote adoption still needs the deployment owner to qualify the same-host lease boundary, the immutable source/runner retention policy and resource controls. Until then, automatic artifact retention remains disabled.

### Supervised remote-host callsite

The `--supervised` mode is intended to replace only the isolated-copy/run/final-validation portion of the deployment owner's existing remote rehearsal. It executes **on the remote host**, after that owner has acquired the existing deployment lock, verified actual backup/worker inactivity and headroom, and completed the exact candidate's full backup inspection. It does not acquire deployment authority, select a backup, stop timers, change the running release, or inspect provider state. Those existing callsite safeguards remain mandatory and are not replaced by an input hash.

The former static runner (`tools/rehearsal`) is absent from this checkout. This checkout does not supply a replacement runner for this callsite. Before adoption, the deployment owner must provide and qualify an independently reviewed runner that implements the documented `--data-dir` and `--report` contract for the exact candidate.

The host coordinator stages a new operation and pinned static runner under the exclusive artifact lease. It then releases that lease before dispatch; the runner opens the **same inode**, bind-mounted as `/artifact.lease` inside its `RootDirectory`, acquires exclusive custody, and checks the explicit host device/inode before opening the copied database. No terminal receipt exists during this handoff, and no output is enrolled. Concurrent cleanup may inspect other enrollments, but cannot treat this pending operation as disposable. After successful service termination, the host reacquires and revalidates the original lease and checks the source, runner, report and output before finalizing provenance. Lease contention, wrong inode, existing operation identity, failed service or uncertain client outcome produces no terminal receipt and is never retried automatically.

The command preserves the actual deployment rehearsal's service isolation and limits: `Type=exec`, isolated `RootDirectory`, working directory `/`, CPU quota 100%, memory 512 MiB, no swap, runtime maximum 180 seconds, stop timeout five seconds, control-group kill, private network and devices, API virtual filesystems and no-new-privileges. Only the existing artifact lease is additionally bind-mounted; canonical recovery input is not mounted into the runner's root. Literal absolute paths exclude systemd specifier and path-list metacharacters. The uniquely named transient unit uses wait/collect, not a timer or persistent service. Its runtime/control-group limit is owned by systemd and survives coordinator/client death. A 210-second client wait does not authorize assuming the service stopped: unresolved outcomes retain the operation and require owner inspection.

The checked-in suite covers real local exclusive lease acquisition and inode rejection,
plus a modeled systemd-dispatch handoff with a local subprocess/SQLite consumer.
It checks service isolation/resource arguments but does not run a privileged systemd
unit or establish actual mount/network namespaces, cgroup custody or the remote timeout.
The deployment owner must qualify those properties for the exact runtime package before
adoption. The local receipts are rehearsal provenance, not disposal authority.

The helper validates the supplied runner's report, including its size and declared
table proofs. It does not implement the runner's logical digest or enforce limits
on the runner's SQLite page cache or scratch files. A replacement runner must define
and version its logical proof, preserve duplicate multiplicities and table/column
identity, and fail closed on cancellation, scratch I/O errors and unsupported data.
Qualify its peak memory and scratch usage under the existing isolation limits before
adoption. Do not compare proofs across incompatible runners, enlarge the 512 MiB
service limit or infer artifact-collection authority from a rehearsal report.

### Disposable successful rehearsal outputs

`rehearsal_operation.py --discard-passed-output` is a separate, explicit temporary-output policy. After this invocation creates a new operation, the isolated runner has terminated, the lease is reacquired, immutable inputs are revalidated and the semantic report is accepted, the helper durably writes terminal provenance and removes only its newly created temporary `data/firecontroller.sqlite`. It then writes a compact disposal receipt with the discarded output hash and size, logical proof and preserved source/runner identities. This is not a claim of byte-equivalent recovery and does not expand the redundant-file collector. Replaying the pinned runner against the retained source can reproduce the logical rehearsal proof, not necessarily the exact discarded bytes.

The default still retains outputs. The deployment owner must select and authorize disposable mode for a new rehearsal; do not use it to adopt old data. Failed, timed-out, interrupted or ambiguous runs preserve their database if disposal has not unlinked it. An interruption after unlink but before receipt publication can leave neither the database nor a disposal receipt. Inspect the original operation and retained terminal provenance; do not replay automatically. Existing operation identities refuse execution; no recursive cleanup, historical enrollment, backup removal, release removal or timer change is performed. The source and runner must be outside the private operation root. Reports, original inputs and current/rollback material remain retained. If final disposal or its receipt fails, report the error and inspect the original operation rather than automatically replaying it.

Tests exercise real SQLite mutation, successful temporary-output removal, independent fresh replay, failure preservation and refusal to adopt prior output. This is local qualification, not evidence that a live deployment used the mode. Future backend deployment preparation must select this callsite explicitly; installing the image/rollout successor templates alone does not activate it.

## Replacement binary overlays

The image-construction helper recognizes the current `Install qualified clean develop FireController` marker and the historical `Install qualified FireController` marker. New producers use `image_layers.overlay_history` with the exact source revision instead of duplicating a label string. Recognition alone never permits replacement: each terminal layer must match its compressed digest and size, uncompressed diff identity, and an archive containing only the regular `fcd` file with mode `0555`. Unknown or empty history boundaries remain untouched, and mixed-content layers refuse.

This only changes the newly constructed image manifest and preserves the runtime configuration. It does not delete images, tags, content-store blobs or rollback references, and does not reclaim bytes retained by older images. A producer must adopt the helper explicitly in a freshly reviewed operation; changing the library alone does not modify an existing rendered operation.
