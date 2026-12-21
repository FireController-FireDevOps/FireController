# Host heartbeat packaging

The heartbeat is an opt-in Linux systemd oneshot and timer. Before enabling
the timer, the host administrator installs the unit and the script, provisions
the root-owned `operator-heartbeat` and `operator-health-tools` directories
under `/var/lib/firecontroller`, and installs the private `heartbeats.json`
configuration (mode `0600`). Set the installed service's readiness URL for
the intended instance. Do not place credentials in the unit or its arguments.

For a configured backup heartbeat, provision the root-owned
`/var/lib/firecontroller/operator-health` directory before enabling the timer
and arrange for the trusted publisher to write only redacted mirror JSON
files into it. A reachability-only installation does not need this directory.
A configured backup heartbeat without mirrors reports a failure without
suppressing the reachability check.

The service hides the application's state directory behind a read-only
temporary filesystem. It binds back only the exact configuration and script,
and the redacted mirror directory if present at startup, all read-only.
It does not create missing host paths or bind database, backup, or offsite
storage into the namespace.
