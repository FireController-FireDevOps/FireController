# Prepare an offline skills plugin

The client bundler can prepare a version-matched skills marketplace or an account-plugin overlay in an explicit local output directory. Preparation does not publish a marketplace, update a connected account, install anything, modify permissions, or configure a worker credential. The existing MCP connection is separate.

Run from the release's exact checkout:

```sh
python3 tools/release/package-clients.py build-plugin --source REVISION --output DIRECTORY
```

Choose an output directory that does not exist. The tool refuses to replace an existing directory or overlay file. The output holds the Claude Code and Codex marketplace manifests, their FireController plugin manifests, and release-matched copies of the skill guidance. Use the target client's ordinary installation process only after checking the source revision and reviewing the resulting artifact. The bundle's separate checked local path is documented in [Install local skills](releases.md#install-local-skills).

The plugin set includes onboarding and review-health guidance as optional resources. Features not present in the selected checkout or not exposed by the connected instance remain unavailable; a skill is not feature enablement.
