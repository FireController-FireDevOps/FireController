# Releases

## Same-user trust scope

The deployment and rehearsal helpers under `tools/deploy` trust the installation operator account they run as. A process running as that account, or as root, can already replace the image, the helpers and the database, so changing a file or directory entry in place while a helper runs is outside the helpers' protection. The helpers check identities, digests and leases to catch mistakes, interruptions and other accounts, not to defend against that operator. Review findings that only describe a same-user or root process editing, replacing or relinking operation files mid-run are declined with this section as the reason. Findings about other accounts, provider workers, interruptions, crashes and I/O errors stay in scope.

## Install local skills

The client packaging tool can copy the operational skill guidance from an exact, checksum-verified release bundle into a chosen client root. The default invocation plans the changes; use the tool's `install-skills --help` to select a supported layout and confirm an explicit apply. The installer preserves unrelated host-local metadata. It does not change the running daemon, publish a plugin, or grant tool permissions.

Apply only to a user home or repository scope whose destination directories and ancestors are under trusted control and cannot be changed by untrusted accounts during installation. If you cannot ensure that, use a private scope or leave the operation in plan mode. The installer checks paths but does not provide isolation from concurrent directory changes. For managed links, this requirement also applies to the `current` pointer, the selected generation, and their ancestors for as long as any installed link can reach them. Keep those paths and all files in each linked generation under trusted custody. Installation verifies the selected package contents at that time; it does not continuously reverify those files or prevent later edits. If lifetime custody cannot be maintained, do not use managed links.

In default copy mode, apply replaces checked files individually, not as one bundle. Apply only one verified bundle at a time to a given scope. If apply stops partway through, stop consuming guidance from that scope until a complete apply of the intended verified bundle succeeds without another writer.

A successful copy-mode apply updates only the files in the incoming bundle. It does not remove companion files retired by a newer release, because they cannot be distinguished from host-local resources. If retired guidance must not remain readable, use a fresh trusted scope. Do not delete files from an existing scope on the basis of absence from the new bundle alone.

Managed installation updates each eligible skill link separately. If apply stops partway through, keep the verified predecessor generation available, verify that the active path still selects the intended revision, and rerun the same install before retiring the predecessor. If verification fails, stop rather than forcing the remaining link.

For offline plugin preparation from exact source, see [Prepare an offline skills plugin](plugin.md).

## Retry a native bundle build

Treat the archive, not the checksum alone, as the completion marker. An interrupted build can leave only the checksum, and a retry will not overwrite it. Use a fresh output path instead of removing the existing checksum or reusing an output still owned by another publisher.
