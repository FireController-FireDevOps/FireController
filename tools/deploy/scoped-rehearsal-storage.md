# Scoped populated rehearsal storage v1 (private candidate)

The canonical renderer requires an installation-owned policy for bounded
execution. Schema-unchanged evidence is not permission to launch a rehearsal.
Configure a dedicated fixed, thick, non-overcommitted ext4 filesystem, on
separate backing from protected host data, with a private mode-0700 root owned
by the installation's dedicated nonroot rehearsal account. It must not start
with an unrelated directory (including lost+found), and must not have nested,
shared, or alias mounts. The host-side reserve root is checked separately.
Mount topology alone cannot establish physical backing independence.

The installed policy must pin exact compiled launcher and qualified
migration runner digests. The compiled launcher must be a regular file owned
by the dedicated nonroot rehearsal account and must not be group- or
world-writable. A matching digest and execute permission do not make a
root-owned launcher admissible. The actual runner is supplied by the installation,
not built by this repository's test fixture. Do not enroll a digest merely
because the binary exists. Before qualifying a supervised launcher digest,
the installation owner must demonstrate that the staged launcher starts in the
same supervised `RootDirectory` and execution environment. Generated bounded supervised report
custody and explicit supervised failure observation require systemd 255 or newer and the exact invocation receipt to
establish recovery authority. Even with an exact invocation receipt, a fast successful
run may finish before the observer pins its live cgroup. The producer may finish that
run normally, but the receipt alone does not authorize recovery after an interrupted
report handoff. Ordinary supervised completion without those
observation modes can run on systemd 252 and supplies no recovery authority.
A successful start does not establish invocation proof. A host-side launcher probe is not this
evidence; host-linked interpreters or libraries may be absent
inside the supervised root. ABI v1 keeps the existing argument names and
consumer lease inode/flock but requires a locally mounted read-only lease
descriptor (foreground), or opening the supplied lease path in O_RDONLY
mode (supervised). The staged runner must honor explicit data/report paths
and SQL/file temporary storage must stay under the provided bounded TMPDIR.
The report remains untrusted until the parent verifies it and durably publishes
the exact bytes at the same canonical report path used by prior receipts.

The producer and supervised service must use the same nonroot dedicated
account with room to acquire the original exclusive flock; the surrounding
installer still needs permission to start the transient service. Linux
Landlock ABI 5 is required. Before copying the DB the installer checks
the runner's authorized digest, then launcher presence and kernel support.
Scoped failed auto-disposition still requires exact old failure evidence.
It may retire only an exact launcher and an empty wrapper-output directory
once termination is proven. Changed launch files, temporary residue, and
reports retain unresolved work and never become promotion evidence.

The path-filtered PR workflow is designed to qualify bounded storage in a
disposable GitHub-hosted VM at the exact PR comparison. The independent SQLite
backend syscall trace is the evidence for filesystem exhaustion on a SQLite file
operation. The native packaged foreground and transient supervised launches
check durable reports, recorded SQLite failure without success evidence, cleanup,
and denied file-content writes to parent-owned evidence. The runner's separate
48 MiB allocation on the 32 MiB fixture checks the ENOSPC marker only; it would
also fail on an empty filesystem and does not establish SQLite causality.
Landlock ABI 5
does not restrict all file metadata changes; this fixture does not establish that
evidence owned by the same account is immutable. This does not qualify
the installation-provided runner or production storage backing. A supported
installation qualification still must establish those facts before release.

Keep the qualification results scoped to the mode and storage observed. A
foreground TEMP-spill witness does not qualify supervised TEMP spill or an
alternate data root. A normal successful run is not evidence that interruption
can be reconciled; a final process observation and the continued readability of
its retained descriptor are separate checks. Likewise, matching visible report
links do not by themselves establish that their directory entry was durably
published.
