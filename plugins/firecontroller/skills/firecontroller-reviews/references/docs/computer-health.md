# Computer health

**In short:** the [wake helper](worker-wake.md) on each computer sends FireController a small reading of its memory and disk. FireController shows it, and tells the project's coordinator each time the computer gets short, before chats there freeze. It can also hold back new workers and ask chats to slow down, once a project turns that on. It never stops or kills anything.

## What a reading holds

A helper reports only on the environment it runs in. In WSL that is WSL, named "WSL on HOST", not Windows. Only Linux gives readings; elsewhere the helper logs that once and sends none.

- **Memory:** total, free, and the stall: the share of the last minute in which everything waited for memory. Stall is what freezes a computer, and it shows before free memory runs out.
- **Memory groups:** up to three groups with their own limit that hold agent chats, such as a systemd service. Such a group can freeze every chat at its own limit while the computer still has gigabytes free, so it is judged on its own. A job in a small group of its own is left out, because holding it back is what its limit is for.
- **Disk:** total and free where the home directory lives.
- **Biggest users:** the top three. An agent chat counts with everything it started. A user is a program name, a size and, for a chat, its ID.

Command lines are never read. The helper reads a process's environment only to find which chat started it, and sends nothing else from it, because both can hold secrets.

A reading goes out every minute, and every 15 seconds while the computer is short. In between, the helper looks at the stall alone every 5 seconds, and when it starts rising the next reading goes out early. It can then get through before the computer freezes; if it does not, the computer counts as gone quiet. One helper reports to every project its manager login follows, and each project's settings and workers apply to that project alone.

## Levels

The levels are constants in [`internal/computers/record.go`](https://github.com/FireController-FireDevOps/FireController/blob/fb0a2c6f4eae4a77dfaca5cfcd832dc466542c72/internal/computers/record.go). They come from one PC in December 2026. When it froze, stall went from 1% to 13% in 20 seconds and to 98% within 9 minutes, with over 5 GB of memory still free: the group holding the chats was at its limit. But stall also reached 14% or more, for up to four minutes, while the chats' own group hardly stalled: one job was held back at its own small limit, or something was read back from swap. So stall counts at once only where memory is short too, and anywhere else when it lasts.

Stall counts:

- for the computer, when under 25% of its memory is free;
- for a chat group, when it uses 90% or more of its limit;
- for both, whatever is free, once stall of 10% or more has gone on for 5 minutes.

| State | When |
| --- | --- |
| Tight | Stall of 10% or more that counts; or under 10% memory free; or under 5% disk free |
| Very tight (`worse`) | Stall of 40% or more that counts, or under 4% memory free. It stays until it recovers |
| Fine again (`ok`) | Three minutes with stall under 5%, at least 15% memory free and at least 7% disk free |
| Gone quiet (`quiet`) | No reading for 5 minutes, found by the next [health check](instance-health.md#detectors). Time in which FireController itself was down does not count |
| Off (`off`) | The helper said it was stopping, such as at a normal shutdown. Nobody is alerted |

The memory graph uses Linux’s estimate of how much memory is available (`MemAvailable`). This includes memory Linux expects to reclaim from cached files. Each group’s bar shows its full charge (`memory.current`), including cached files, against the lower of its `memory.high` and `memory.max` limits. A group can therefore look almost full while the graph still shows plenty free. A parent group also includes its children, so adding the bars would count some memory twice.

The list shows nonzero stalls, including those below 1%, and how often each group met its limit since the last reading. Meeting the limit alone does not trigger an alert. Stall still counts under the rules above, even if the computer as a whole has memory free.

## What FireController does

`settings.workers.computer_steps` decides, per project. The default, `report`, only tells the coordinator what it saw and what it would have done. With `act` it also takes the steps:

1. **Tight:** new workers for that computer wait, and working chats there are asked not to start anything heavy. A waiting launch still ends after its usual hour.
2. **Very tight:** the worker whose chat uses the most is asked to finish up or stop it. If the biggest user is not a claimed worker's chat, the coordinator is told what it is instead.
3. **Fine again:** new workers can start, and those who were asked are told to carry on.

Changing the setting to `report` releases the stored launch hold on the next worker-launch poll, even if the computer helper is offline. This does not rewrite its last reading, episode or existing instruction acknowledgments; those still update with computer reports. When the setting cannot be read, launch polling retains the last stored hold decision.

The helper passes a request on only to a chat that is working, so nobody is woken to be told to slow down. If the connection fails before the helper can send the request, the service can offer it again. If delivery is uncertain, the helper avoids a duplicate. Paused and retired workers are not asked. The one exception is the worker asked to stop: it gets the all-clear as an inbox message, which wakes it.

FireController's own CLI reviews run on its server, not on the workers' computers, so there are none to hold back. The request covers the reviews and tests that workers run themselves.

## Who hears

The project's coordinator gets a message every time: at each step, when it recovers, and once if 15 minutes after a step it has not helped. Each says what was seen, what was done or would have been done, and how many chats were reached. Without a coordinator the operators get it.

A computer that goes quiet also opens a critical [`computer_quiet`](instance-health.md#detectors) issue, which reaches the user's phone, because the coordinator may be on the computer that froze. FireController cannot tell a freeze from a computer that sleeps or loses its connection, so those alert too. One computer is one issue, whatever the number of projects, and there is none while any project still hears from it.

## Where to see it

The computer's tile on the [Health tab](instance-health.md#access), `fc health computers` and MCP `health_computers_list` show the same: the latest reading and the last 20 things FireController saw and did. Anyone who can read the project may read it. A computer that is off or quiet is dropped after 7 days.

The `computers` table of the `instance_health` domain keeps only the latest memory and disk reading and the events.

## Codex usage

Health shows each Codex window's percentage left and expected reset, the credit balance when known and whether wakes are waiting. The lowest percentage comes first. Tap a reset or hover over a relative time for the exact time in your time zone. The computer list in the CLI and MCP includes the same figures in `codex`. Times there are Unix seconds. `reached` is the plan limit. `held` takes the [credit setting](worker-wake.md#when-codex-is-out-of-usage) into account.

The helper samples every 15 minutes even when no wake is due. Wake checks can refresh the reading sooner. It checks the login before and after each reading with `account/read`. The computer report carries a random series ID, never the email, account key or provider reply. A change of login starts a separate series when the helper can distinguish the logins. The server keeps at most 96 samples from the last day alongside the computer, one per quarter hour. It drops optional history first if the record is full. The computer list returns just the latest reading.

A worker's page, message form and open job question show when a Codex wake will wait. The [send receipt](worker-pause.md#what-senders-are-told) tells agents too. Only active, unpaused workers with a current Codex claim on the reporting computer qualify. A warning expires at the earliest of the expected reset, 20 minutes after the usage reading or five minutes without a computer report. A failed read, an uncertain login, a stopped helper or a fresh reading that permits wakes clears the warning. The [wake helper](worker-wake.md#when-codex-is-out-of-usage) decides when to wake the waiting chats.

### Private history on the computer

The helper keeps up to 90 days of quarter-hour readings in `~/.local/state/fc-wake/usage.json`, separated by local account keys. If Codex supplies only an email address, the helper still reports usage. Unnamed workspaces that return the same email without an account ID can share history and reset estimates.

The old logger's CSV has no reliable account key. Run `python3 tools/wake/usage_history.py import` once to preserve its successful readings separately in `usage-unassigned.json`. It skips raw replies, errors and identities. Keep the CSV intact. After at least three days with both running, run `python3 tools/wake/usage_history.py compare` and check differences and gaps before disabling the old timer.

## Claude usage

When Claude Code reports a limit, Health shows how much is left, when it resets and how old the reading is. The CLI and MCP computer list include the same figures under `claude`, with times in Unix seconds. The server accepts a reading up to one minute ahead of its clock, as it does for Codex. A window disappears at its reset. If neither window is available, the Claude section disappears. A low or zero reading never pauses work or produces a worker warning.

Both readers use the default local Claude Code login. They never read the sign-in token. Use them on a computer with one Claude account. A failed read leaves the previous reading to age and expire.

### Scheduled readings on Linux or WSL

With the computer owner’s agreement, set `"claude_usage": true` in the [wake helper configuration](https://github.com/FireController-FireDevOps/FireController/blob/fb0a2c6f4eae4a77dfaca5cfcd832dc466542c72/tools/wake/README.md#configuration). It defaults to off. Restart the updated helper. At startup and then every 15 minutes it runs only `claude -p "/usage" --output-format stream-json --verbose` with closed input and a 30-second timeout. It never sends a chat prompt. The helper reads the [structured usage report](https://code.claude.com/docs/en/agent-sdk/typescript#sdkusagereport) for the session and all-model weekly meters, subtracts the percentages used from 100 and ignores model-specific rows. It discards the command output.

Before enabling scheduled readings, check the [startup hooks](https://code.claude.com/docs/en/headless) that run under the computer owner’s login in their home directory. A hook can make its own model call outside the usage report. If that could happen, leave scheduled readings off and use the status line.

The command can be rate limited. Missing reports, unsuccessful results and timeouts do not trigger immediate retries. If a timeout cuts off a report before the helper detects use, a charge or overflow, the timer retries after 15 minutes. The missing data could hide a charge. A field with an unexpected type invalidates the reading. The helper still checks the remaining events for charges and retries at the usual interval if none are reported. If a run reports tokens or a charge, or its output exceeds 1 MiB and could hide a charge, the helper logs a warning and stops the timer across restarts. If it cannot save that stop, the timer stops only until the helper next starts, so set `claude_usage` to false before restarting. Check the installed Claude Code version and confirm the command is free before removing `~/.local/state/fc-wake/claude-usage-stopped` and restarting. Set `claude_usage` to false to disable the timer.

### Optional status line on Linux or WSL

[Claude Code’s status line](https://code.claude.com/docs/en/statusline) can also supply either window after a subscriber’s first API response. Keep it for updates between checks and when the usage command is unavailable. The newest successful source supplies the entire reading.

First install the matching [wake helper](worker-wake.md) and test it with sample input. The following example shows the optional Claude Code setting in `~/.claude/settings.json`.

```json
{
  "statusLine": {
    "type": "command",
    "command": "$HOME/.local/lib/firecontroller/wake/fc-wake -claude-statusline"
  }
}
```

Only add the `statusLine` key with the computer owner’s agreement. Leave all other settings alone. If a status line already exists, keep it. A wrapper would need to pass the same input to both commands and preserve the original output even if the reader fails. This reader works independently of the timer.

The reader prints nothing. If the command is missing, fails or receives no limits, the custom status line remains blank and the session can continue. A failed read leaves the previous observation to age and expire. To disable this source, remove just the added key. The helper can keep reporting any unexpired reading.

The private file `~/.local/state/fc-wake/claude-usage.json` holds the latest reading and up to 200 local session hashes with cumulative API time. The reader checks for an increase in that time so a redraw of an idle session cannot refresh the reading. Each marker lasts until the last window it tracks expires. At capacity, a new session waits for space so an old redraw cannot replace a fresh reading. The scheduled check can still supply readings. A fresh reading can replace corrupt data in a readable private cache file. It can also replace a reading left more than a minute in the future when the clock went back. Neither the session markers nor the original input go to FireController. The computer’s normal report carries only the observation time, window lengths, percentages left and resets.

## Expected resets

The Workers list hides a computer when its last Claude reading or expected reset expires and it has no Codex reading. It checks each minute, even without a new response.

Open **Usage** in the private Workers list or look at Health to compare the accounts on each computer. Before starting a worker, agents use `health_computers_list` or `fctl health computers`. Check the reading’s age. The provider’s percentages and reset times stay in `codex` and `claude`. Estimates are separate, under `codex_expected` and `claude_expected`, with a `weekly` time and an `extra` list in Unix seconds. Estimates never change a percentage, start work or lift a hold.

After Claude’s weekly time passes without a newer weekly reading, the helper shows one more week as expected. It stops projecting if the observed weekly times shift. Codex’s weekly times have moved, so the helper never projects them. A manual weekly time is a fallback only when the provider does not give a current weekly time. The next provider time replaces it.

On the Linux or WSL computer, use the installed helper or ask an agent on that computer to do it. Replace these example dates with future times and explicit offsets.

```sh
helper="$HOME/.local/lib/firecontroller/current/bin/fc-wake"
"$helper" -usage-reset claude extra 2027-01-04T09:00:00+13:00 3
"$helper" -usage-reset codex weekly 2027-01-05T18:00:00+13:00
"$helper" -usage-reset claude extra clear
```

The optional number is the total number of days, starting with the date given. A single extra needs no count. Up to 31 upcoming times are kept, repeating at the same local time on the computer. Each disappears when it passes or a new weekly reading shows an early refill. When the weekly fallback repeats, a refill across the regular weekly boundary leaves the next extra in place. Use `clear` in place of a date to clear that kind. For a weekly fallback choose a time within the next seven days.

Settings stay in private files in `~/.local/state/fc-wake` and apply across projects. Codex uses the account of the last saved reading, which must be less than 20 minutes old. After switching accounts wait for that login’s reading before editing. Claude uses this computer’s single default login. Only the upcoming times travel with the computer report. No restart, new chat or web search is needed.
