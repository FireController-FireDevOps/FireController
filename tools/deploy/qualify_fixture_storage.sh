#!/usr/bin/env bash
# Disposable fixture qualification; never use an installed runner.
set -euo pipefail
[[ ${RUNNER_ENVIRONMENT:-} == github-hosted ]]
[[ ${GITHUB_ACTIONS:-} == true && ${GITHUB_EVENT_NAME:-} == pull_request ]]
[[ ${EXPECTED_SHA:-} =~ ^[a-f0-9]{40}$ ]]
[[ "$(git rev-parse HEAD)" == "$EXPECTED_SHA" ]]
[[ ${RUNNER_TEMP:-} == /* && $RUNNER_TEMP != / ]]
for executable in strace fallocate mkfs.ext4 findmnt mountpoint timeout; do command -v "$executable"; done
parent="$(mktemp -d "$RUNNER_TEMP/fc-storage-proof.XXXXXX")"
mount_path="$parent/volume"
image="$parent/private.ext4"
retain_fixture() {
    printf '%s\n' 'Fixture volume not proven unmounted; leaving its directory in place' >&2
    if (( $1 == 0 )); then exit 1; fi
    exit "$1"
}
cleanup() {
    local status=$? probe
    if [[ -L "$mount_path" || ( -e "$mount_path" && ! -d "$mount_path" ) ]]; then
        retain_fixture "$status"
    fi
    if [[ -d "$mount_path" ]]; then
        if mountpoint -q -- "$mount_path"; then
            sudo umount -- "$mount_path" || retain_fixture "$status"
        else
            probe=$?
            (( probe == 32 )) || retain_fixture "$status"
        fi
        if mountpoint -q -- "$mount_path"; then
            retain_fixture "$status"
        else
            probe=$?
            (( probe == 32 )) || retain_fixture "$status"
        fi
    fi
    if ! rm -rf -- "$parent" && (( status == 0 )); then status=1; fi
    exit "$status"
}
trap cleanup EXIT
mkdir -m 700 "$mount_path"
fallocate -l 32M "$image"
mkfs.ext4 -q -F -m 0 -E nodiscard "$image"
[[ "$(stat -c %b "$image")" -ge 65536 ]]
sudo mount -o loop,nosuid,nodev "$image" "$mount_path"
sudo mount --make-private "$mount_path"
sudo chown "$(id -u):$(id -g)" "$mount_path"
chmod 700 "$mount_path"
[[ "$(findmnt -n -o FSTYPE --mountpoint "$mount_path")" == ext4 ]]
[[ "$(stat -c %d "$mount_path")" != "$(stat -c %d "$parent")" ]]
# mkfs.ext4 seeds a root-owned recovery directory, not a rehearsal workspace.
# At this exact fresh mount only, rmdir refuses any unexpected payload.
lost_found="$mount_path/lost+found"
[[ "$mount_path" == "$parent/volume" && ! -L "$mount_path" ]]
[[ "$(findmnt -n -o TARGET --mountpoint "$mount_path")" == "$mount_path" ]]
[[ -d "$lost_found" && ! -L "$lost_found" ]]
[[ "$(stat -c %u:%d "$lost_found")" == "0:$(stat -c %d "$mount_path")" ]]
sudo rmdir -- "$lost_found"
mkdir -m 700 "$parent/protected"
if [[ ${QUALIFY_SCOPED_OBSERVED_SUCCESS_WITNESS:-0} == 1 ]]; then
    timeout --foreground --signal=TERM --kill-after=5s 45s \
        python3 -u tools/deploy/qualify_scoped_launches.py "$mount_path" "$parent/protected" \
        "$RUNNER_TEMP/scoped-write-scope" "$RUNNER_TEMP/scoped-fixture-runner" --witness-observed-supervised-success
    printf 'Original observed-v2 success handoff and recovery proof passed at %s\n' "$EXPECTED_SHA"
    exit 0
fi
for kind in wal temp; do
    for check in under_limit sqlite_full; do
        operation="$mount_path/$kind-$check"
        mkdir -m 700 "$operation" "$operation/data" "$operation/tmp"
        if [[ "$check" == sqlite_full ]]; then size=67108864; else size=2097152; fi
        trace="$parent/$kind-$check.strace"
        env TMPDIR="$operation/tmp" SQLITE_TMPDIR="$operation/tmp" strace -f -yy \
            -e trace=pwrite64,pwritev,write,fsync,fdatasync,fallocate,close -o "$trace" \
            python3 tools/deploy/sqlite_capacity_fixture.py "$operation/data" "$kind" "$size" "$check"
        python3 tools/deploy/verify_backend_sqlite_trace.py "$trace" "$operation" "$kind" "$check"
        if [[ "$check" == sqlite_full ]]; then
            printf '%s\n' control > "$parent/outside-after-full"
            test "$(cat "$parent/outside-after-full")" = control
        fi
        rm -r -- "$operation"
    done
done
printf 'BACKEND ONLY: exact revision %s, WAL/temp ENOSPC and outside control passed\n' "$EXPECTED_SHA"

python3 tools/deploy/qualify_scoped_launches.py "$mount_path" "$parent/protected" \
    "$RUNNER_TEMP/scoped-write-scope" "$RUNNER_TEMP/scoped-fixture-runner"
printf 'Packaged launch and cleanup matrix passed at %s; oversized probe is not SQLite write proof\n' "$EXPECTED_SHA"
if [[ ${QUALIFY_SCOPED_SUPERVISED_FAILURE:-0} == 1 ]]; then
    timeout --foreground --signal=TERM --kill-after=5s 45s \
        python3 -u tools/deploy/qualify_scoped_launches.py "$mount_path" "$parent/protected" \
        "$RUNNER_TEMP/scoped-write-scope" "$RUNNER_TEMP/scoped-fixture-runner" --settle-supervised-failure
    printf 'Original supervised failure handoff and recovery proof passed at %s\n' "$EXPECTED_SHA"
fi

# Requested diagnostic only until the hosted fixture qualifies original
# cgroup-events retention. Do not broaden the ordinary required lane.
if [[ ${QUALIFY_SCOPED_SUPERVISED_SUCCESS_WITNESS:-0} == 1 ]]; then
    timeout --foreground --signal=TERM --kill-after=5s 45s \
        python3 -u tools/deploy/qualify_scoped_launches.py "$mount_path" "$parent/protected" \
        "$RUNNER_TEMP/scoped-write-scope" "$RUNNER_TEMP/scoped-fixture-runner" --witness-supervised-success
fi
