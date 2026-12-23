# Prepare an offline skills plugin

The client bundler can prepare a version-matched skills marketplace or an account-plugin overlay in an explicit local output directory. Preparation does not publish a marketplace, update a connected account, install anything, modify permissions, or configure a worker credential. The existing MCP connection is separate.

Use the release's exact revision in a complete, non-shallow Git checkout. If the checkout is shallow, obtain a full clone or run `git fetch --unshallow` against a remote with complete history, then check out the release revision.

For a marketplace directory:

```sh
python3 tools/release/package-clients.py build-plugin --source REVISION --output DIRECTORY
```

Choose an output directory that does not exist, using a canonical path through trusted directory ancestors rather than a symlink or junction. On POSIX the generated tree is owner-private throughout generation. The tool refuses to replace an existing output directory or modify the permissions of existing ancestors. The marketplace output holds the Claude Code and Codex marketplace manifests, their FireController plugin manifests, and release-matched copies of the skill guidance. Use the target client's ordinary installation process only after checking the source revision and reviewing the resulting artifact. The bundle's separate checked local path is documented in [Install local skills](releases.md#install-local-skills).

For an overlay archive that updates an existing account plugin, supply that plugin's current `.codex-plugin/plugin.json` as the base manifest and choose a new output archive path:

```sh
python3 tools/release/package-clients.py account-plugin-archive --source REVISION --base-manifest BASE_MANIFEST --output ARCHIVE
```

The tool refuses to replace an existing overlay file. The archive is intended for Plugin Creator's `update_plugin` overlay workflow for an eligible existing account plugin; it is not a complete dashboard-submission ZIP. It prepares the archive only; applying it remains a separate account-plugin update. The overlay includes app and policy metadata captured from the supplied base manifest, not a live account snapshot or a conditional update. Before applying the archive, read the target plugin's current manifest again and verify it still matches the base used to build the archive. If any setting or selected release changed, stop, obtain the current base and rebuild to a new output path. Hold exclusive account-update custody from the final manifest check through application, or use a verified supported account-side conditional update that binds application to the checked revision. If neither is available, stop: this offline tool cannot prevent a concurrent account change from being overwritten. Do not apply a stale or uncertain archive.

The plugin set includes onboarding and review-health guidance as optional resources. Features not present in the selected checkout or not exposed by the connected instance remain unavailable; a skill is not feature enablement.
