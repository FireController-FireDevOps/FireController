# Releases

## Deployment tool prerequisites

This branch carries the deployment tools ahead of the full server. Use a tested `develop` checkout for deployment. The tools expect the server to pause admission during deployment and replay retained reviews on a copy. This branch does not yet provide those operations. A missing operation must stop the rollout.

For an interrupted deploy, recovery checks the rollout ID on the pod template and the running controller. A redeploy can reuse the same source and image. Before a crash-loop retry, keep the held rollout’s replay results separate from the new attempt. After returning to the prior template, restore its catalog even when both images use the same helper generation. When the candidate is live, verify its saved replay results against the digest recorded for that release and promote them before clearing the rollout hold.

Before upgrading from an S3-only restore proof, configure and test the Google destination under `operator-offsite-v1/google` in the host data directory. The installer requires `offsite.json` and the `state` directory there before replacing the proof unit. It does not create provider credentials.

The trial follows every page of active projects. If the browser launches, it must finish its page report. A missing browser image is recorded as unavailable.

The release helper builds a client bundle for each offered platform. It includes the wake helper and its installer. The host also keeps the previous recovery helper for backups made before an upgrade. Only complete, marked snapshots count towards automatic pruning.

## Same-user trust scope

Deployment tooling runs under and trusts the installation operator account. A process running as that account, or as root, can already replace the image, the helpers and the database, so changing a file or directory entry in place while a helper runs is outside the helpers' protection. The helpers check identities, digests and leases to catch mistakes, interruptions and other accounts, not to defend against that operator. Review findings that only describe a same-user or root process editing, replacing or relinking operation files mid-run are declined with this section as the reason. Findings about other accounts, provider workers, interruptions, crashes and I/O errors stay in scope.

## Install local skills

The client packaging tool can copy the operational skill guidance from an exact, checksum-verified release bundle into a chosen client root. The native client bundle includes the skill files but not `tools/release/package-clients.py`. Before going offline, obtain a trusted checkout of the [FireController source repository](https://github.com/FireController-FireDevOps/FireController) at the full source revision recorded in the bundle's `source.json`. Use that revision's installer, not a newer checkout or an assumed bundled script.

From the matching checkout, with Python 3 available, set `CLIENT_ARCHIVE` to the archive path, `CLIENT_ARCHIVE_SHA256` to its trusted 64-character SHA-256, and `RELEASE_SOURCE` to its full 40-character Git revision. For example, to plan a Codex user-scope installation on Linux:

```sh
python3 tools/release/package-clients.py install-skills \
  --archive "$CLIENT_ARCHIVE" --sha256 "$CLIENT_ARCHIVE_SHA256" \
  --source "$RELEASE_SOURCE" --client codex --scope-root "$HOME"
```

Choose `claude-code`, `codex`, or `codex-legacy` for the intended client layout and use the explicit user home or repository root as `--scope-root`. The default invocation plans the changes; use `install-skills --help` for details, and add `--apply` only after reviewing the plan and satisfying the custody requirements below. For managed installation, also pass the existing active generation pointer as `--managed-current` as described below. The installer preserves unrelated host-local metadata. It does not change the running daemon, publish a plugin, or grant tool permissions.

Apply only to a user home or repository scope whose destination directories and ancestors are under trusted control and cannot be changed by untrusted accounts during installation. If you cannot ensure that, use a private scope or leave the operation in plan mode. The installer checks paths but does not provide isolation from concurrent directory changes. For managed links, this requirement also applies to the `current` pointer, the selected generation, and their ancestors for as long as any installed link can reach them. Keep those paths and all files in each linked generation under trusted custody. Installation verifies the selected package contents at that time; it does not continuously reverify those files or prevent later edits. If lifetime custody cannot be maintained, do not use managed links.

On Linux, copy mode checks that the selected scope, destination directories, and existing package file paths are owned by the current user and are not writable by other users through group or other mode permissions. This applies before reusing even byte-identical files. There is no verified predecessor record for copied skills yet, so apply does not overwrite a differing existing file. A matching `SKILL.md` name is not proof of provenance. If a file is blocked, the installer lists the affected paths and leaves the scope unchanged. Use a fresh trusted scope instead of forcing the install.

Copy mode is not supported on Windows or macOS until destination ACL enforcement is verified. On those platforms, use managed mode with `--managed-current` and an existing verified release generation. Before switching the `current` pointer, independently verify the staged generation against the release archive, its checksum and source revision, and every expected packaged skill file. Existing links follow the pointer immediately, so neither plan nor apply with `--managed-current` can verify a generation before it is active. Managed links still require the lifetime custody above. Apply one verified bundle at a time. If apply is interrupted, do not use guidance from that scope until the intended bundle can be fully verified and applied without another writer. Copy mode does not remove retired companion files or unrelated host-local resources.

Managed installation updates each eligible skill link separately; first adoption or migration can temporarily expose a mixed or incomplete set. Before apply, stop consumers of guidance in that scope; keep them stopped and the active generation and destination paths stable until both operational skill links resolve through the intended verified current generation. Concurrent edits by processes running as the installation operator are unsupported. If apply stops partway through, keep the verified predecessor generation available, verify that the active path still selects the intended revision, and rerun the same install before retiring the predecessor. If verification of the selected generation fails, stop using the linked guidance and restore the previous verified pointer before trying again. Do not force the remaining link.

For offline plugin preparation from exact source, see [Prepare an offline skills plugin](plugin.md).

## Retry a native bundle build

Treat the archive, not the checksum alone, as the completion marker. An interrupted build can leave only the checksum, and a retry will not overwrite it. Use a fresh output path instead of removing the existing checksum or reusing an output still owned by another publisher.
