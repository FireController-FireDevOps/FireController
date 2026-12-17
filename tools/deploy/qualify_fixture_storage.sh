#!/usr/bin/env bash
# Disposable fixture qualification; never use an installed runner.
set -euo pipefail
[[ ${RUNNER_ENVIRONMENT:-} == github-hosted ]]
[[ ${GITHUB_ACTIONS:-} == true && ${GITHUB_EVENT_NAME:-} == pull_request ]]
[[ ${EXPECTED_SHA:-} =~ ^[a-f0-9]{40}$ ]]
[[ "$(git rev-parse HEAD)" == "$EXPECTED_SHA" ]]
[[ ${RUNNER_TEMP:-} == /* && $RUNNER_TEMP != / ]]
for executable in strace fallocate mkfs.ext4 findmnt; do command -v "$executable"; done
parent="$(mktemp -d "$RUNNER_TEMP/fc-storage-proof.XXXXXX")"
mount_path="$parent/volume"
image="$parent/private.ext4"
mounted=false
cleanup() {
    if $mounted; then
        sudo umount -- "$mount_path" || return
    fi
    rm -rf -- "$parent"
}
trap cleanup EXIT
mkdir -m 700 "$mount_path"
fallocate -l 32M "$image"
mkfs.ext4 -q -F -m 0 -E nodiscard "$image"
[[ "$(stat -c %b "$image")" -ge 65536 ]]
sudo mount -o loop,nosuid,nodev "$image" "$mount_path"
mounted=true
sudo mount --make-private "$mount_path"
sudo chown "$(id -u):$(id -g)" "$mount_path"
chmod 700 "$mount_path"
[[ "$(findmnt -n -o FSTYPE --mountpoint "$mount_path")" == ext4 ]]
[[ "$(stat -c %d "$mount_path")" != "$(stat -c %d "$parent")" ]]
for kind in wal temp; do
    for check in under_limit sqlite_full; do
        operation="$mount_path/$kind-$check"
        mkdir -m 700 "$operation" "$operation/data" "$operation/tmp"
        if [[ "$check" == sqlite_full ]]; then size=67108864; else size=2097152; fi
        trace="$parent/$kind-$check.strace"
        env TMPDIR="$operation/tmp" SQLITE_TMPDIR="$operation/tmp" strace -f -yy \
            -e trace=pwrite64,pwritev,write,fsync,fdatasync,fallocate -o "$trace" \
            python3 tools/deploy/sqlite_capacity_fixture.py "$operation/data" "$kind" "$size" "$check"
        if [[ "$check" == sqlite_full ]]; then
            grep -E 'ENOSPC|EDQUOT' "$trace" | grep -F -- "$operation/"
            printf '%s\n' control > "$parent/outside-after-full"
            test "$(cat "$parent/outside-after-full")" = control
        fi
        rm -r -- "$operation"
    done
done
printf 'BACKEND ONLY: exact revision %s, WAL/temp ENOSPC and outside control passed\n' "$EXPECTED_SHA"

mkdir -m 700 "$parent/protected"
python3 tools/deploy/qualify_scoped_launches.py "$mount_path" "$parent/protected" \
    "$RUNNER_TEMP/scoped-write-scope" "$RUNNER_TEMP/scoped-fixture-runner"
printf 'Packaged launch modes qualified using a fixture only at %s\\n' "$EXPECTED_SHA"
