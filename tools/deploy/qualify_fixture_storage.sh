#!/usr/bin/env bash
# Disposable fixture qualification; never use an installed runner.
set -euo pipefail
if (( $# != 1 )); then
    printf '%s\n' 'Expected one qualification phase' >&2
    exit 2
fi
case $1 in
    backend|foreground|supervised-failure|supervised-success|supervised-observed-success) phase=$1 ;;
    *) printf '%s\n' 'Expected one qualification phase' >&2; exit 2 ;;
esac
[[ ${RUNNER_ENVIRONMENT:-} == github-hosted ]]
[[ ${GITHUB_ACTIONS:-} == true && ${GITHUB_EVENT_NAME:-} == pull_request ]]
[[ ${EXPECTED_SHA:-} =~ ^[a-f0-9]{40}$ ]]
[[ "$(git rev-parse HEAD)" == "$EXPECTED_SHA" ]]
[[ ${RUNNER_TEMP:-} == /* && $RUNNER_TEMP != / ]]
for executable in strace fallocate mkfs.ext4 findmnt mountpoint timeout; do command -v "$executable"; done
parent="$(mktemp -d "$RUNNER_TEMP/fc-storage-proof.XXXXXX")"
mount_path="$parent/volume"
image="$parent/private.ext4"
mount_pending=
mount_attempted=
retain_fixture() {
    printf '%s\n' 'Fixture volume not proven unmounted; leaving its directory in place' >&2 || :
    if (( $1 == 0 )); then exit 1; fi
    exit "$1"
}
cleanup() {
    local status=$? probe
    # A mount still in flight can complete after every probe below.
    [[ -z "${mount_pending:-}" ]] || retain_fixture "$status"
    # Before a mount was attempted, the absent volume cannot need unmounting.
    # rmdir refuses any unexpected contents and never follows a symlink.
    if [[ -z "${mount_attempted:-}" && -d "$parent" && ! -L "$parent" && ! -e "$mount_path" && ! -L "$mount_path" ]]; then
        if rmdir -- "$parent"; then
            exit "$status"
        fi
        retain_fixture "$status"
    fi
    # After a mount attempt, absence and a lookup failure are both uncertain.
    if [[ -L "$mount_path" || ! -d "$mount_path" ]]; then
        retain_fixture "$status"
    fi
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
    # A mount that completed after the probes (an interrupted `sudo mount`)
    # is never entered: removal stays on the parent's filesystem and fails.
    if ! rm -rf --one-file-system -- "$parent" && (( status == 0 )); then status=1; fi
    exit "$status"
}
trap cleanup EXIT
mkdir -m 700 "$mount_path"
fallocate -l 32M "$image"
mkfs.ext4 -q -F -m 0 -E nodiscard "$image"
[[ "$(stat -c %b "$image")" -ge 65536 ]]
mount_attempted=1
mount_pending=1
sudo mount -o loop,nosuid,nodev "$image" "$mount_path"
mount_pending=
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
case "$phase" in
    backend)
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
        printf 'BACKEND ONLY: exact revision %s, WAL/temp ENOSPC or EDQUOT and outside control passed\n' "$EXPECTED_SHA"

        CGO_ENABLED=0 go test ./tools/deploy/fixtures/scoped_report_runner \
            -run '^TestScopedFixtureLogicalFullLeavesFreeSpace$' -count=1
        (
            cd tools/deploy
            FC_SCOPED_REQUIRE_LOGICAL_FULL_TRACE=1 python3 -B -m unittest \
                test_scoped_sqlite_strace.ScopedSqliteStraceTest.test_native_microsecond_capacity_write_reaches_descriptor_observer \
                test_scoped_sqlite_strace.ScopedSqliteStraceTest.test_trace_of_real_logical_sqlite_full_does_not_qualify
        )
        python3 tools/deploy/qualify_scoped_launches.py "$mount_path" "$parent/protected" \
            "$RUNNER_TEMP/scoped-write-scope" "$RUNNER_TEMP/scoped-fixture-runner"
        printf 'Packaged launch and cleanup matrix passed at %s; oversized probe is not SQLite write proof\n' "$EXPECTED_SHA"
        ;;
    foreground)
        # Fail closed if the observer or the separate fixture's reap stalls. A timeout
        # is not a witness or evidence that the child is gone; the mount cleanup still
        # refuses any unmount failure and retains its directory. Each lane times out
        # with INT, which unwinds Python through the owned-client cleanup (TERM
        # would kill it with the client still running), and allows 15s for that
        # cleanup's bounded terminate and kill waits before the hard kill. The lane
        # still fails (124); a stopped client never proves the service stopped.
        timeout --foreground --signal=INT --kill-after=15s 75s \
            python3 -u tools/deploy/qualify_scoped_launches.py "$mount_path" "$parent/protected" \
            "$RUNNER_TEMP/scoped-write-scope" "$RUNNER_TEMP/scoped-fixture-runner" --trace-foreground
        printf 'Independent foreground SQLite WAL/temp write proof passed at %s\n' "$EXPECTED_SHA"
        ;;
    supervised-failure)
        timeout --foreground --signal=INT --kill-after=15s 45s \
            python3 -u tools/deploy/qualify_scoped_launches.py "$mount_path" "$parent/protected" \
            "$RUNNER_TEMP/scoped-write-scope" "$RUNNER_TEMP/scoped-fixture-runner" --settle-supervised-failure
        printf 'Original supervised failure handoff and recovery proof passed at %s\n' "$EXPECTED_SHA"
        ;;
    supervised-success)
        timeout --foreground --signal=INT --kill-after=15s 45s \
            python3 -u tools/deploy/qualify_scoped_launches.py "$mount_path" "$parent/protected" \
            "$RUNNER_TEMP/scoped-write-scope" "$RUNNER_TEMP/scoped-fixture-runner" --witness-supervised-success
        ;;
    supervised-observed-success)
        timeout --foreground --signal=INT --kill-after=15s 45s \
            python3 -u tools/deploy/qualify_scoped_launches.py "$mount_path" "$parent/protected" \
            "$RUNNER_TEMP/scoped-write-scope" "$RUNNER_TEMP/scoped-fixture-runner" --witness-observed-supervised-success
        printf 'Original observed-v2 success handoff and recovery proof passed at %s\n' "$EXPECTED_SHA"
        ;;
esac
