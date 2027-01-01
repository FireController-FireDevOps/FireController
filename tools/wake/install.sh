#!/bin/sh
# Build fc-wake and run it as a systemd user service that starts with the
# machine (WSL needs user lingering on). Rerun after pulling changes.
set -eu
: "${FC_WAKE_PROFILE_FILE:?set FC_WAKE_PROFILE_FILE to the manager profiles file}"
: "${FC_WAKE_PROFILE:?set FC_WAKE_PROFILE to the project manager profile name}"
case "$FC_WAKE_PROFILE_FILE" in /*) profiles=$FC_WAKE_PROFILE_FILE ;; *) profiles=$PWD/$FC_WAKE_PROFILE_FILE ;; esac
case "$profiles$FC_WAKE_PROFILE" in
  *'
'*) echo 'Profile arguments cannot contain newlines.' >&2; exit 2 ;;
esac
if [ "$#" -gt 0 ]; then
  case "$1" in /*) ;; *) set -- "$PWD/$1" ;; esac
fi
cd "$(dirname "$0")/../.."
lib="$HOME/.local/lib/firecontroller/wake"
mkdir -p "$lib" "$HOME/.config/systemd/user"
if [ "$#" -gt 0 ]; then
  install -m 0755 "$1" "$lib/fc-wake.new"
elif [ ! -f go.mod ]; then
  # Run from an installed client release instead of a checkout.
  install -m 0755 bin/fc-wake "$lib/fc-wake.new"
else
  CGO_ENABLED=0 "${GO:-go}" build -trimpath -o "$lib/fc-wake.new" ./tools/wake
fi
"$lib/fc-wake.new" -profile-file "$profiles" -profile "$FC_WAKE_PROFILE" -verify
mv "$lib/fc-wake.new" "$lib/fc-wake"

# codex is a Node script, so the service needs node on PATH too.
path="$HOME/.local/bin:/usr/local/bin:/usr/bin:/bin"
if node_bin=$(command -v node); then path="$(dirname "$node_bin"):$path"; fi

unit="$HOME/.config/systemd/user/fc-wake.service"
# Escape quoted unit values. The colon prefix disables command variable expansion.
unit_value() {
  printf '%s' "$1" | sed 's/\\/\\\\/g; s/"/\\"/g; s/%/%%/g'
}
cat >"$unit.new" <<EOF
[Unit]
Description=FireController worker wake-ups
After=network-online.target

[Service]
Environment="PATH=$(unit_value "$path")"
ExecStart=:"$(unit_value "$lib/fc-wake")" -profile-file "$(unit_value "$profiles")" -profile "$(unit_value "$FC_WAKE_PROFILE")"
Restart=always
RestartSec=30

[Install]
WantedBy=default.target
EOF
unit_changed=1
if cmp -s "$unit.new" "$unit"; then unit_changed=0; fi
manager_reachable=0
if systemctl --user show-environment >/dev/null 2>&1; then manager_reachable=1; fi
if [ "$unit_changed" = 1 ] && [ "$manager_reachable" = 0 ]; then
  rm -f -- "$unit.new"
  echo "fc-wake: changed unit not applied; user service manager unreachable. Restore access to the user service manager and rerun the installer." >&2
  exit 1
fi
mv "$unit.new" "$unit"

if [ "$manager_reachable" = 1 ]; then
  systemctl --user daemon-reload
  systemctl --user enable fc-wake.service
  systemctl --user restart fc-wake.service
  systemctl --user --no-pager status fc-wake.service
  exit 0
fi

# The user service manager is running but this shell cannot reach it: its
# control socket ($XDG_RUNTIME_DIR/systemd/private) was replaced by a dead
# socket file and there is no user D-Bus to fall back on. The manager still
# supervises the service, so stop the old helper and let Restart=always start
# the new binary, only when the loaded unit's configuration is unchanged.
uid=$(id -u)
manager="/sys/fs/cgroup/user.slice/user-$uid.slice/user@$uid.service"
pids=""
for procs in "$manager"/app.slice/fc-wake.service/cgroup.procs "$manager"/fc-wake.service/cgroup.procs; do
  [ -r "$procs" ] || continue
  for pid in $(cat "$procs"); do
    exe=$(tr '\0' '\n' <"/proc/$pid/cmdline" 2>/dev/null | head -n 1 || true)
    if [ "$exe" = "$lib/fc-wake" ]; then pids="$pids $pid"; fi
  done
done
if [ -z "$pids" ]; then
  echo "fc-wake: cannot reach the user service manager and no fc-wake service is running; run: systemctl --user restart fc-wake.service" >&2
  exit 1
fi
kill -TERM $pids
echo "fc-wake: user service manager unreachable; stopped old helper (pid$pids), waiting for systemd to start the new binary"
waited=0
while :; do
  for procs in "$manager"/app.slice/fc-wake.service/cgroup.procs "$manager"/fc-wake.service/cgroup.procs; do
    [ -r "$procs" ] || continue
    for pid in $(cat "$procs"); do
      case " $pids " in *" $pid "*) continue ;; esac
      if [ "$(readlink "/proc/$pid/exe" 2>/dev/null || true)" = "$lib/fc-wake" ]; then
        echo "fc-wake: running the new binary as pid $pid"
        waited=-1
      fi
    done
  done
  [ "$waited" -lt 0 ] && break
  if [ "$waited" -ge 60 ]; then
    echo "fc-wake: the new helper did not start within 60 s; run: systemctl --user restart fc-wake.service" >&2
    exit 1
  fi
  sleep 2
  waited=$((waited + 2))
done
