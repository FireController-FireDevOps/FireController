# Skills plugin

**In short:** the `firecontroller` plugin installs the FireController skills (`firecontroller-use`, `firecontroller-reviews`, `firecontroller-onboard`, `firecontroller-review-health-check`) in Claude Code and Codex and keeps them matched to the server. Install it once per machine; it replaces hand-installed skill copies.

## What it contains

For Claude Code the plugin carries skills only; the MCP connection stays as configured for each worker (a claude.ai connector or a bound `fcmcp` launcher), because its URL and worker binding differ per instance and per chat. For Codex the skills go into the account plugin that already carries the connector, so one plugin holds both.

Use a complete, non-shallow Git checkout at the release's exact revision for either packaging workflow. If shallow, use a full clone or run `git fetch --unshallow` against a remote with complete history, then select the release revision.

To prepare a separate archive for an existing App-backed account plugin, run `tools/release/package-clients.py account-plugin-archive --source REVISION --base-manifest BASE_MANIFEST --output ARCHIVE`. Use that plugin's current `.codex-plugin/plugin.json` and a new archive path. The archive does not infer or migrate external connector files or non-default skills paths.

`tools/release/package-clients.py build-plugin --source REVISION --output DIR` writes the marketplace for one exact revision. Choose an output directory that does not exist, using a canonical path through trusted directory ancestors rather than a symlink or junction. On POSIX the generated tree is owner-private throughout generation. The tool refuses to replace an existing output directory or modify the permissions of existing ancestors. The skills are the same self-contained copies the [client bundle](releases.md#install-local-skills) installs: links to `docs/` point at release-matched copies inside each skill. The tree holds:

- `.claude-plugin/marketplace.json` for Claude Code, and `.agents/plugins/marketplace.json` for Codex, both listing one plugin, `firecontroller`.
- `plugins/firecontroller/` with `.claude-plugin/plugin.json`, `.codex-plugin/plugin.json` and `skills/`.
- `source.json` naming the source revision.
- `.markdownlint-cli2.jsonc` from that revision so the push hook checks the generated guides with the same rules as their source. Before pushing from a fresh deployment worktree, deploy installs the locked root tools with npm if they are missing.

The version is `0.1.<commit count>`, so every new revision is a newer version for hosts that compare versions. Hosts namespace the skills as `firecontroller:firecontroller-use` and so on.

## Publishing

With `"plugin": {"branch": "plugin"}` in the [deploy settings](hosting.md#one-command-deploy-and-its-settings), deploy checks the plugin after verifying the server rollout. It compares the built tree with the published branch using the previous release's generated source and version labels. If the tree differs or the comparison cannot be made, deploy builds with the current labels and pushes to the branch (`remote` defaults to `origin`). The same deploy updates this machine's Claude Code and Codex installs of the marketplace. A failure is reported and does not undo the deploy.

## Install

Claude Code:

```sh
claude plugin marketplace add FireController-FireDevOps/FireController#plugin
claude plugin install firecontroller@firecontroller
```

Then turn on auto-update for the marketplace (`/plugin`, Marketplaces tab), or set `"autoUpdate": true` on its `extraKnownMarketplaces` entry in `~/.claude/settings.json`. Third-party marketplaces do not auto-update by default. Claude Code refreshes auto-updating marketplaces in the background of an interactive session; `/reload-plugins` or a new session loads the update. `claude plugin update firecontroller@firecontroller` updates at once.

Codex (CLI, app and IDE, on any machine signed in to the account): the skills ride in the operator's account plugin, the App-backed plugin that already carries the FireController connector. With `"codex_account_plugin": "<plugin_id>"` in the deploy settings' `plugin` object, deploy builds an overlay archive (`package-clients.py account-plugin-archive`: the plugin's name, app and interface kept, version `<major>.<minor>.<commit count>`, the skills added). It compares the archive hash using the previous release's labels with the hash recorded after the last successful upload. A differing hash or missing comparison triggers an upload with the current labels through Plugin Creator's `update_plugin`. Before building it, deploy reads the live plugin's release ID and settings in one call, and the upload replaces only that release: if the plugin changed in between, its release can't be read, or its root manifest has app or policy settings the archive would change, nothing is uploaded. Codex's local copy of the plugin is not used, because it can be older. `update_plugin` must be allowed without a prompt in the deploying machine's `~/.codex/config.toml`:

```toml
[apps.connector_openai_plugin_creator.tools.update_plugin]
approval_mode = "approve"
```

Codex installs sync the account plugin when a session starts and list the skills as `<plugin name>:firecontroller-use` and so on. Open Codex app chats need `codex app-server daemon restart`. The git marketplace above also works for Codex (`codex plugin marketplace add OWNER/REPO --ref plugin`), but Codex never refreshes it on its own, so use it only without an account plugin.

Use your own repository and branch for a self-hosted instance. Remove hand-installed copies of the same skills after installing (for example `~/.claude/skills/firecontroller-*`, `~/.agents/skills/firecontroller-*` or `~/.codex/skills/firecontroller-*`), since hosts list both and do not merge them.
