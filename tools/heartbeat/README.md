# Host heartbeat packaging

The heartbeat is an opt-in Linux systemd oneshot and timer. Before enabling
the timer, the host administrator installs the unit and the script, provisions
the root-owned `operator-heartbeat` and `operator-health-tools` directories
under `/var/lib/firecontroller`, and installs the private `heartbeats.json`
configuration (mode `0600`). Set the installed service's readiness URL for
the intended instance. Do not place credentials in the unit or its arguments.

For a configured backup heartbeat, provision the root-owned
`/var/lib/firecontroller/operator-health` directory before enabling the timer
and arrange for the trusted publisher to write only owner-private redacted
mirror JSON files into it. In the same private configuration that names the
backup ping URL, set `backup_instance_id` to the intended Controller's exact
`instance_id`, and `backup_mirrors` to a nonempty list of the expected mirror
basenames, such as `["s3.json"]`. Get these values from the configured Controller
instance and publisher inventory, not from whichever files happen to exist.
Use distinct basenames of at most 128 characters including the final lowercase
`.json`. The first character must be an ASCII letter or digit; the remaining
name can contain ASCII letters, digits, dots, underscores or hyphens.
`restore-proof.json` remains owned by instance health. Up to eight destinations
are supported.

`heartbeat.py --check-config` reports whether the settings suit that version
of the script. A deploy runs it on the host before it builds, and refuses when
a needed value is missing.

A reachability-only installation does not need this directory or these
backup settings. A configured backup heartbeat fails if its expectations
are missing or invalid, if any expected mirror is missing, from another
instance, more than five minutes old, or dated in the future. Unlisted
mirrors cannot substitute for an expected one. This does not suppress the
reachability check or report private configuration values. Both the local report
and the ping body identify failed destinations only by their one-based position
in the configured list, without mirror basenames or publisher labels.

The service hides the application's state directory behind a read-only
temporary filesystem. It binds back only the exact configuration and script, read-only, and the redacted
mirror directory if present at startup, where the backup check writes its own
result, `heartbeat.json`, for instance health.
It does not create missing host paths or bind database, backup, or offsite
storage into the namespace.
