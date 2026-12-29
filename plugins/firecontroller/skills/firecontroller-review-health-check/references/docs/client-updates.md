# Client updates

A FireController service carries the client programs built from its own source. Each machine that uses the service can fetch them and stay on the same release, with no checkout, Go toolchain or access to the controller's host. This document owns that contract. [Skills plugin](plugin.md) covers the skills, which update separately.

## What the service offers

The [container image](container-runtime.md) can hold one bundle for each platform under `/usr/share/firecontroller/clients`, beside a `manifest.json` that names the source revision and each archive's size and SHA-256. A bundle contains `fc`, `fcmcp`, `fc-wake` and its installer, the documentation and the skills, but not `fcd`. `fcd --client-bundles DIR` selects another folder. A service without a manifest offers nothing and works as usual. If the manifest does not match its files, the service logs `client_bundles_unavailable` and also offers nothing.

Any current credential can read `GET /api/v1/client-bundles` and `GET /api/v1/client-bundles/{platform}/{sha256}`. Naming the digest means a deploy between the two calls gives a 404 instead of different bytes.

[`deploy.py`](hosting.md#one-command-deploy-and-its-settings) and the [published images](releases.md) include `linux-amd64`, `linux-arm64` and `darwin-arm64`. Windows clients cannot replace themselves; use WSL there, or replace the programs by hand from a release archive.

## An installation

| Path under `~/.local/lib/firecontroller` | Holds |
| --- | --- |
| `<revision>/` | One release. Manual cleanup keeps the newest three and any that a file in `~/.local/bin` or `~/.config/firecontroller` still names. |
| `current` | Link to the selected release. Launchers point here. |
| `wake/fc-wake` | The [wake helper](worker-wake.md), only where it is installed |
| `auto-update.json` | The followed profile. Automatic updates are on while this file exists. |
| `update-state.json` | The last check and the last failure |

`fctl clients status` reads a consistent snapshot of the local installation without contacting the service. An explicit installation root works even if the account has no home directory.

## Set up a machine

Each machine has its own installation, choice and state, so repeat this on each one. It needs a [private profile](agent-client.md) for the service.

1. Get `fc` from a bundle. With a credential file and `jq`:

   ```sh
   url=https://fc.example.net/api/v1/client-bundles platform=linux-amd64
   auth="Authorization: Bearer $(cat /path/to/credential)"
   sum=$(curl -fsS -H "$auth" "$url" | jq -r ".bundles[] | select(.platform == \"$platform\").sha256")
   curl -fsS -H "$auth" -o clients.tar.gz "$url/$platform/$sum"
   echo "$sum  clients.tar.gz" | sha256sum -c - && tar -xzf clients.tar.gz bin/fc
   ```

2. Install the release and switch on automatic updates:

   ```sh
   bin/fc --profile NAME clients update --create
   ~/.local/bin/fctl --profile NAME clients auto-update on
   ```

3. Point launchers and MCP hosts at `~/.local/lib/firecontroller/current/bin/`. To wake chats on a Linux or WSL machine, also run `sh ~/.local/lib/firecontroller/current/tools/wake/install.sh`; the [wake helper](https://github.com/FireController-FireDevOps/FireController/blob/7a3a2b203b04c5cc16fae116fd205a8a82066405/tools/wake/README.md) then updates with the rest.

Automatic updates are off until a machine's user switches them on. Switching them on lets the followed service replace these programs, so follow only a service you trust. `fctl clients auto-update off` stops them.

## How an update runs

`fc-wake` and every running `fcmcp` look after the machine they run on. Together they ask the service at most once every 15 minutes, and only one update runs at a time. A machine that runs neither can call `fctl clients update` from its own scheduler; it uses the followed profile.

The machine follows the service exactly, including back to an older release. Before a new release is selected:

1. The download must have the size and SHA-256 from the manifest.
2. The archive may hold only plain files and folders inside its own folder. Its `source.json` must name the expected revision, this platform and the digest of each program.
3. The new programs run from their temporary folder. `fc` must report its revision and complete `doctor` with the followed profile, `fcmcp` must complete an MCP handshake, and an installed wake helper's successor must accept this machine's wake configuration.

Then `current` moves in one step. If a check fails, the machine stays on the release it has.

On the deploying workstation, local bundle refresh defers normal pruning until launcher repinning and every configured skill install succeed. If that follow-up fails, the same refresh does not prune; retry the incomplete postflight. Automatic checks leave old releases in place because they cannot discover every custom launcher directory. Manual cleanup checks the two directories above. Move launchers elsewhere to the current link before manual cleanup.

Running programs keep the files they opened. An open chat uses its old `fcmcp` until it reconnects, and its next tool result carries the [`client_update` notice](agent-client.md).

## The wake helper

The running `fc-wake` notices its new file and continues as that program in the same process. It first waits until it is not delivering a wake, starting or archiving a chat, or sending a report. Waiting wakes keep their saved position in the event stream, so the new helper picks them up.

Only one helper can own the local wake state. A second copy exits before counting a trial start. The new helper stays on trial until one worker or project has received validated wake pages or authenticated keepalives for two continuous minutes. A normal page or quiet timeout can roll over to the next wait. A failed connection or a gap over 30 seconds restarts the two minutes. If it starts more than three times without getting there, the helper records the failed starts before putting the previous helper back. The next update check reports the failure. A rollback can proceed while an updater contacts the service. The updater preserves any newer rollback failure and checks again before automatically installing a helper. `fc` and `fcmcp` stay on the new release.

## When an update fails

An unreachable service does not count as a failure; the next check tries again. A release that fails its checks is tried three times. The machine then opens one `controller_fault` [health issue](instance-health.md) naming the machine, the revision and the reason, and waits for another release or a manual `fctl clients update`. The next successful update resolves the issue.

To go back to one release, switch automatic updates off and install its bundle with `fctl clients update --bundle FILE --sha256 HEX --source REVISION`.

### Helper recovery

If the wake helper's trial file is damaged or its installed revision cannot be read during a trial, wakes can continue. Automatic updates leave the previous helper in place. Run `fctl clients update` on the affected machine. It verifies the offered release and starts a fresh trial, even for the same revision. It preserves `wake/fc-wake.previous` for rollback.

If there is no usable previous helper, reinstall one from a release you know works. On Linux or WSL, turn off automatic updates and wait for any current update to finish. Stop `fc-wake.service` with `systemctl --user stop fc-wake.service`. Move the damaged `wake/fc-wake.trial` file aside if present. Run `sh ~/.local/lib/firecontroller/<revision>/tools/wake/install.sh` for the known working release. Check that the service is running and connected before turning automatic updates back on.

## What is trusted

The machine trusts the service named in its profile: its TLS connection and instance ID identify it, and the digests come from that service. Bundles carry no separate signature, so someone who controls the service can also replace the clients of every machine that follows it.
