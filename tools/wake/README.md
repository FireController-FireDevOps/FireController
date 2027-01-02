# fc-wake

`fc-wake` wakes agent chats on this machine when one of their FireController workers receives a message a job becomes ready to start, or an inbox message remains unacknowledged. [Worker wake-ups](../../docs/worker-wake.md) owns the contract.

## How it works

The helper is not a worker and has no credential of its own. It finds every worker profile already on this machine (`~/.config/firecontroller/*/profiles.json` and `~/.config/firecontroller/*/*/profiles.json`, once per worker) and holds each worker's own incoming-message stream with that profile, so it sees only what that worker can see. When several profiles bind the same worker (such as a manager login beside the worker's own), it logs a WARNING at start, watches with the first whose stream works, and moves to the next profile when one fails before streaming; that failover also opens a `wake_failed` health issue naming the broken profile. Skip or remove the broken one.

On a `message.sent` or `job.ready` event it waits for the burst to settle (`settle_seconds`, default 20, up to three times that) and holds wakes through `quiet_hours`. It reads the worker's pause state and wake location from FireController. A paused worker is not woken; if its chat is working, it is [asked to finish up](../../docs/worker-pause.md#what-the-paused-worker-is-told). Codex and Claude Code wakes use `min_interval_seconds` (default 120). Claude.ai routines use the [live worker interval](../../docs/worker-wake.md#routine-wake-interval), which defaults to 15 minutes. The journal records when the interval holds a routine wake and how many events are covered when it fires.

| Location kind | Woken when | Delivery |
| --- | --- | --- |
| `codex` | its host is this machine | A busy chat open on the shared Codex app-server (`~/.codex/app-server-control/app-server-control.sock`) is steered with `turn/steer` into its running turn. Otherwise `codex queue --thread`: the process holding the chat (CLI, desktop app or IDE panel) runs it as a new turn after any running turn. A chat the shared app-server has unloaded is resumed there after queueing, so it runs the wake at once instead of when next opened. |
| `claude` | its host is this machine and the session is running | The session's messaging socket from `~/.claude/sessions/<pid>.json`, with its key file. Set `"crossSessionInbound": "accept"` in `~/.claude/settings.json` so sessions do not ask Deliver/Deny. |
| `routine` | this machine holds the routine's token, or lists it in `routine_runs` | `POST /v1/claude_code/routines/{id}/fire`. Make the token at claude.ai/code/routines (routine, Edit, Trigger +, API, Generate token). When the session is replaced, re-pin the same routine; the id and token stay valid. |

With a [manager login](../../docs/worker-wake.md#host-enrollment-without-a-worker-profile) it also sends [computer health](../../docs/computer-health.md) readings of the environment it runs in, on Linux only. It sends program names, sizes and chat IDs, never command lines or anything else from a process's environment. It never stops a program.

## Configuration

On Linux or WSL, `claude_usage` enables [scheduled Claude usage readings](../../docs/computer-health.md#scheduled-readings-on-linux-or-wsl). Leave it off unless the computer owner agrees.

`~/.config/firecontroller/wake/config.json` is optional and holds only local settings:

```json
{
  "quiet_hours": {"start": "23:30", "end": "07:00"},
  "routine_tokens": {"trig_...": "/home/me/.config/firecontroller/wake/coordinator.token"},
  "routine_runs": ["trig_..."],
  "skip": ["my-paused-profile"],
  "outage_minutes": 10,
  "codex_spend_credits": false,
  "host_wake_profiles": ["my-existing-project-manager"],
  "command_status": ["/home/me/bin/my-runner", "result", "{id}"],
  "command_unfinished_exit": 76
}
```

`host` overrides the machine name (default `hostname`), and `skip` lists profile names not to watch. Quiet hours use the machine's local time zone.

`outage_minutes` tells project coordinators when FireController has not answered for that long, and when it is back. It is off when left out. `-check` lists the chats it would tell. [When FireController is down](../../docs/worker-wake.md#when-firecontroller-is-down) has the details.

Codex wakes wait while Codex is out of usage, even when the account has credits. `codex_spend_credits` set to true lets them spend credits instead. [When Codex is out of usage](../../docs/worker-wake.md#when-codex-is-out-of-usage) has the details.

`command_status` lets [workers sleep while a command runs](../../docs/worker-wake.md#commands-that-workers-wait-for). It is the command that looks one up: an absolute program path and its arguments, one of them exactly `{id}`. It runs without a shell. It must exit with `command_unfinished_exit` while the command still runs, and with the command's own exit status once it has ended.

`host_wake_profiles` is optional. List one existing local manager profile; it covers every project that login manages, so plugin-only Codex workers need no local profile. Each worker's own Codex claim is served automatically. A second profile is only needed for projects the first login does not manage; a project is never followed twice. `-check` lists each project as ready or skipped without waking a chat; `-test-wake` remains a manual test for named local worker profiles only.

## Run

```sh
sh ~/.local/lib/firecontroller/current/tools/wake/install.sh   # install and (re)start the user service
GO=/path/to/go tools/wake/install.sh                      # the same, built from a checkout
journalctl --user -u fc-wake -f                           # watch wakes
~/.local/lib/firecontroller/wake/fc-wake -check           # each worker and the chat it lives in
~/.local/lib/firecontroller/wake/fc-wake -test-wake NAME  # wake the worker's chat now
```

When `systemctl --user` cannot reach the user service manager (on WSL its control socket `$XDG_RUNTIME_DIR/systemd/private` can be replaced by a dead socket file, and Ubuntu has no user D-Bus unless `dbus-user-session` is installed), `install.sh` can restart the helper only if its unit file is unchanged. It stops the running helper, lets `Restart=always` start the new binary and confirms the new process. If the unit file needs to change, the installer leaves it in place and reports failure. Restore access to the user service manager and rerun the installer.

The manager profile and project checkout settings also enable [Codex archive and unarchive on worker retirement and restoration](../../docs/worker-retirement.md#host-chat-archive).

A routine bound to a claude.ai project chat is not listed at claude.ai/code/routines, so no token can be made for it. List it in `routine_runs` instead (`"*"` covers every routine a worker claims, for a machine that is the only one holding the login): the helper runs it with this machine's Claude Code login (`POST /v1/code/triggers/{id}/run`, read from `~/.claude/.credentials.json`, never refreshed by the helper). Such a routine accepts no caller text, so the chat gets the routine's stored prompt. An expired login raises `wake_failed`; starting Claude Code refreshes it.

## Start a chat for a new worker

Install or upgrade `fc-wake` before adding a new config field. [Client updates](../../docs/client-updates.md#the-wake-helper) keep an installed helper on the service's release. Add `project_checkouts` and the existing manager login to the wake configuration on the launch machine (default `~/.config/firecontroller/wake/config.json`). Run the installed `fc-wake -check` against that config before restarting the user service. The check rejects invalid known values and warns about unknown top-level fields, which the helper ignores. Use the canonical project handles listed by `fc-wake -check`.

```json
{
  "host_wake_profiles": ["project-manager"],
  "project_checkouts": {
    "project-handle": "/work/checkouts/project"
  }
}
```

Use the existing absolute path of each project’s main checkout. The helper opens Codex and Claude Code chats in that exact directory. Managers who can enqueue work can start the selected runtime under the local user's normal agent configuration. The host name is a destination selector and the configured profile authenticates the host helper to the project. See [worker spawn](../../docs/worker-wake.md#spawn-a-worker) for the one-call CLI/MCP recipe and launch states.

## Start an approved Codex launch manually

A worker can have one launch attempt. If it already has one, check the result, resume its chat if it started or assign the job to a new worker. If the outcome is unknown, check the host first to avoid running the work twice.

Select the exact active assignment and use the existing host manager binding. The launcher never creates worker credentials, a worker, or a job; it never reassigns either. Configure the current verified Codex model IDs centrally in the host wake configuration:

```json
{
  "launch_models": {"sol": "gpt-6.2-sol", "astra": "gpt-6.3-astra"}
}
```

Update these example IDs to the current models listed by the local Codex app-server. The verified launcher checks catalog availability and effort before claiming the assignment, refuses a catalog-advertised same-role replacement unless you update the configuration or deliberately override, and verifies the actual thread-start model and effort before registering the wake. Catalog presence does not prove account entitlement for inference. To select a role and a per-job effort, run:

```sh
fc-wake -launch -project project-handle -worker worker_ID -job job_ID -job-revision N -model-role sol -effort high
```

Use `-override-model MODEL_ID` deliberately to pin another version; the launcher warns if it differs from the configured current model for that role. The verified mode sends a fixed startup message with no task prose or free-form setup text. FireController checks the current assignment and registers the fresh chat before the launcher sends that message. The worker must receive a valid startup receipt and re-read the matching job before it can act. Ordinary wakes for a manager-registered chat require both the runtime turn acknowledgement and that exact worker receipt, and stop if the original active assignment, revision or chat binding no longer matches. Legacy self-claimed wake locations are unchanged. Manual launch never writes a pending launch for the automatic helper to race, and refuses an existing live launch or wake target. If the first turn is unconfirmed, keep the returned chat ID and inspect the held launch; do not create another chat until the original is accounted for.

In the new chat a successful doctor on the already configured connector is sufficient. The worker does not need a local profile and must not re-register the launcher-owned wake target.

The new registration-first mode currently supports Codex. The existing Claude Code immediate-prompt command remains available and requires `-model` and `-effort` (without the new exact assignment or model role flags) and does not provide this registration guarantee. Claude Code's current background command starts its first prompt before yielding a target; the registration-first mode refuses it rather than starting prematurely. Automatic managed launch continues through its existing host-wake lane.
