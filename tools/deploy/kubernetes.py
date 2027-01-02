#!/usr/bin/env python3
"""Explicit single-writer rollout of an already published image, with bounded drain."""
import argparse
from contextlib import suppress
import uuid
import json
import os
from pathlib import Path, PurePosixPath
import re
import shlex
import stat
import subprocess
import time
import urllib.error
import urllib.parse
import urllib.request

DEFAULT_DRAIN_SECONDS = 600
# Zero-gap handover (docs/hosting.md#zero-gap-handover): the successor pod
# starts beside the old one, holds requests and waits for the daemon lock the
# old daemon releases on exit. Only images that take that lock may roll this
# way, so a Recreate deployment switches after its first such rollout.
HANDOVER_STRATEGY = {"type": "RollingUpdate", "rollingUpdate": {"maxSurge": 1, "maxUnavailable": 0}}
# The fcd argument (and its answer) that marks an image taking the lock.
DAEMON_LOCK_CAPABILITY = "daemon-lock-v1"
LOCK_MARK = "fc-daemon-lock="
CATALOG_MARK = "fc-review-catalog="
# Keep serving while the endpoint removal reaches the ingress (measured well
# under 250 ms on 19 Dec 2026), then stop and release the lock.
PRE_STOP_SECONDS = 1


def missing_options(arguments, help_text):
    """Name the options that fcd's own help does not list; it exits on those."""
    known = set(re.findall(r"^  -([a-z][a-z0-9-]*)", help_text, re.M))
    names = set()
    tokens = iter(arguments)
    for token in tokens:
        flag, equals, _ = token.partition("=")
        if re.match(r"--?[a-z]", flag):
            names.add(flag.lstrip("-"))
        if flag in CONTROLLER_VALUE_NAMES and not equals:
            if next(tokens, None) is None:
                raise RuntimeError("an existing controller argument has no value; live admission is unchanged")
    return sorted(names - known)


class OperatorUnavailable(RuntimeError):
    pass


class NoRedirect(urllib.request.HTTPRedirectHandler):
    def redirect_request(self, *args):
        return None



def rollout_custody_fds():
    """Validate the deployment, generation and backup locks inherited from the host."""
    raw = os.environ.get("FC_ROLLOUT_CUSTODY_FDS")
    if raw is None:
        return ()
    if os.name != "posix" or not re.fullmatch(r"[0-9]{1,10}(?:,[0-9]{1,10}){2}", raw):
        raise ValueError("invalid inherited rollout custody descriptors")
    fds = tuple(int(part) for part in raw.split(","))
    if min(fds) < 3 or len(set(fds)) != 3:
        raise ValueError("invalid inherited rollout custody descriptors")
    for fd in fds:
        try:
            mode = os.fstat(fd).st_mode
        except (OSError, OverflowError):
            raise ValueError("unavailable inherited rollout custody descriptor") from None
        if not stat.S_ISREG(mode):
            raise ValueError("inherited rollout custody descriptor is not a regular file")
    return fds


def artifact_lease_options(custody_fds=()):
    """Preserve an optional local managed-runner lease; never infer remote custody."""
    raw = os.environ.get("FC_ARTIFACT_LEASE_FD")
    if raw is None:
        return {"pass_fds": custody_fds} if custody_fds else {}
    if os.name != "posix" or not re.fullmatch(r"[0-9]{1,10}", raw):
        raise ValueError("invalid inherited artifact lease")
    fd = int(raw)
    if fd < 3:
        raise ValueError("invalid inherited artifact lease")
    try:
        os.fstat(fd)
    except (OSError, OverflowError):
        raise ValueError("unavailable inherited artifact lease") from None
    return {"pass_fds": tuple(dict.fromkeys((*custody_fds, fd)))}


def wait_for_drain(read_status, timeout, sleep=time.sleep, clock=time.monotonic):
    deadline = clock() + timeout
    while True:
        try:
            status = read_status()
        except (OperatorUnavailable, ConnectionError):
            remaining = deadline - clock()
            if remaining <= 0:
                raise RuntimeError("controller did not reconfirm its deployment drain within the verification window") from None
            sleep(min(2, remaining))
            continue
        if status.get("draining") is not True or type(status.get("active_dispatches")) is not int or status["active_dispatches"] < 0:
            raise ValueError("controller did not confirm its deployment drain")
        if status["active_dispatches"] == 0:
            return False
        remaining = deadline - clock()
        if remaining <= 0:
            return True
        sleep(min(2, remaining))


def wait_for_recovery(read_status, expected_instance, timeout=30, sleep=time.sleep, clock=time.monotonic):
    deadline = clock() + timeout
    while True:
        try:
            instance, drain = read_status()
            if instance.get("instance_id") != expected_instance:
                raise ValueError("replacement has an unexpected instance identity")
            if drain.get("draining") is False:
                return
        except (OperatorUnavailable, ConnectionError):
            # Retrying this read does not count a lost response as recovery.
            pass
        remaining = deadline - clock()
        if remaining <= 0:
            raise RuntimeError("replacement did not recover HTTPS and open admission within the verification window")
        sleep(min(1, remaining))


def require_crashloop(api, deployment, pods, container):
    """Prove the old single writer is down before a crash-only replacement."""
    try:
        api("GET", "/api/v1/instance")
    except OperatorUnavailable:
        pass
    else:
        raise RuntimeError("Controller responds; use the normal drained rollout")
    if deployment.get("status", {}).get("readyReplicas", 0) != 0 or len(pods) != 1:
        raise RuntimeError("crash recovery requires exactly one unready Controller pod")
    pod = pods[0]
    owner = [reference.get("uid") for reference in pod.get("metadata", {}).get("ownerReferences", [])
             if reference.get("kind") == "ReplicaSet" and reference.get("controller") is True]
    statuses = [status for status in pod.get("status", {}).get("containerStatuses", [])
                if status.get("name") == container]
    if pod.get("metadata", {}).get("deletionTimestamp") or len(owner) != 1 or not owner[0] or len(statuses) != 1:
        raise RuntimeError("crash recovery could not identify the Controller container")
    status = statuses[0]
    if (status.get("ready") is not False or status.get("restartCount", 0) < 2
            or status.get("state", {}).get("waiting", {}).get("reason") != "CrashLoopBackOff"
            or "terminated" not in status.get("lastState", {})):
        raise RuntimeError("crash recovery requires a previously terminated Controller in CrashLoopBackOff")


def retention_args(current, mode):
    """Change only the selected daemon flag, preserving all other arguments."""
    if mode is None:
        return current
    if not isinstance(current, list) or not all(isinstance(value, str) for value in current):
        raise ValueError("invalid existing controller arguments")
    if mode not in ("dry-run", "enabled"):
        raise ValueError("invalid Controller retention mode")
    if "--" in current:
        raise ValueError("cannot change Controller retention after an argument terminator")
    args = [value for value in current
            if value.split("=", 1)[0] not in ("--retention-dry-run", "-retention-dry-run")]
    return args + (["--retention-dry-run"] if mode == "dry-run" else [])


def remote_mcp_args(current, mode, origin):
    """Validate the existing selector and change only the explicit MCP opt-in."""
    if mode is None:
        return current
    if not isinstance(current, list) or not all(isinstance(value, str) for value in current):
        raise ValueError("invalid existing controller arguments")
    if mode not in ("enable", "disable"):
        raise ValueError("invalid remote MCP mode")

    def require_https(value):
        parsed = urllib.parse.urlsplit(value)
        # Accessing port also rejects malformed or out-of-range ports.
        _ = parsed.port
        if (parsed.scheme != "https" or not parsed.hostname or parsed.username is not None
                or parsed.password is not None or parsed.query or parsed.fragment
                or parsed.path not in ("", "/") or any(c.isspace() for c in value)
                or "?" in value or "#" in value or parsed.netloc.endswith(":")):
            raise ValueError("remote MCP requires a canonical HTTPS origin")

    if mode == "enable":
        require_https(origin)
    result, found, index = [], False, 0
    while index < len(current):
        value = current[index]
        flag, equals, inline = value.partition("=")
        if flag not in ("--remote-mcp-origin", "-remote-mcp-origin"):
            result.append(value)
            index += 1
            continue
        if found:
            raise ValueError("duplicate existing remote MCP origin selector")
        found = True
        index += 1
        if not equals:
            if index == len(current):
                raise ValueError("missing existing remote MCP origin value")
            inline = current[index]
            index += 1
        require_https(inline)
    if mode == "enable":
        if "--" in result:
            raise ValueError("cannot enable remote MCP after an argument terminator")
        result.extend(["--remote-mcp-origin", origin.rstrip("/")])
    return result


HEALTH_FLAGS = {"--health-push-url-file": "/operator/health-push.url",
                "--restore-proof-health-file": "/operator-health/restore-proof.json"}

MERGE_GATE_FLAGS = {"--merge-gate-config": "/operator/merge-gate.json"}
MANAGED_BACKUP_LIMITS = {"--backup-max-bytes": 1 << 40, "--backup-keep": 1000}


CONTROLLER_VALUE_OPTIONS = {
    "--data-dir", "--listen", "--proxy-listen", "--page-picture-service",
    "--page-picture-origin", "--remote-mcp-origin", "--remote-mcp-allowed-origin",
    "--github-token-file", "--github-webhook-secret-file", "--merge-gate-config",
    "--review-cli-parallel", "--review-catalog", "--backup-destination",
    "--backup-interval", "--backup-phase-lease", "--backup-max-bytes", "--backup-keep",
    "--backup-offsite-health-file", "--restore-proof-health-file", "--health-push-url-file",
    "--client-bundles", "--retention-interval", "--retention-review-history",
    "--retention-job-history", "--retention-receipts", "--retention-diagnostics",
    "--retention-review-internals", "--backup-timeout", "--schema-migration-timeout",
}
CONTROLLER_VALUE_NAMES = CONTROLLER_VALUE_OPTIONS | {flag[1:] for flag in CONTROLLER_VALUE_OPTIONS}


def require_existing_backup_schedule(current):
    """A retention edit must not create a new or incomplete backup schedule."""
    required = {"--backup-destination", "--backup-interval", "--backup-keep"}
    values = {}
    tokens = iter(current)
    for token in tokens:
        flag, equals, value = token.partition("=")
        if flag not in CONTROLLER_VALUE_NAMES:
            continue
        if not equals:
            value = next(tokens, None)
            if value is None:
                raise ValueError("missing value of an existing Controller option")
        canonical = "--" + flag.lstrip("-")
        if canonical in required:
            values[canonical] = value
    if not all(values.get(flag) for flag in required):
        raise ValueError("cannot change backup retention without an existing complete backup schedule")


def managed_backup_args(current, option, value):
    """Set only one managed local backup limit, preserving all other arguments."""
    if value is None:
        return current
    if not isinstance(current, list) or not all(isinstance(item, str) for item in current):
        raise ValueError("invalid existing controller arguments")
    if not isinstance(value, int) or isinstance(value, bool) or not 0 < value <= MANAGED_BACKUP_LIMITS[option]:
        raise ValueError("invalid managed backup limit")
    if "--" in current:
        raise ValueError("cannot set a backup limit after an argument terminator")
    if option == "--backup-keep":
        require_existing_backup_schedule(current)
    # Use the same option/value handling as other fixed argument edits.
    return fixed_flag_args(current, "enable", {option: str(value)})


def page_picture_args(current, mode):
    """Set or remove only the dedicated page picture endpoint and enable flag."""
    if mode is None:
        return current
    if not isinstance(current, list) or not all(isinstance(x, str) for x in current) or mode not in ("enable","disable"):
        raise ValueError("invalid page picture arguments")
    flags={"--page-picture-service":"http://firecontroller-page-pictures:8090","--page-picture-origin":"http://127.0.0.1","--page-pictures-enabled":"true"}
    # Go's flag parser consumes the next token for these non-boolean daemon
    # options even when it looks like a managed flag. Preserve those pairs.
    value_options = {
        "--data-dir", "--listen", "--remote-mcp-origin", "--remote-mcp-allowed-origin",
        "--github-token-file", "--review-catalog", "--backup-destination",
        "--backup-interval", "--backup-keep", "--backup-phase-lease",
        "--backup-offsite-health-file", "--health-push-url-file", "--backup-timeout",
        "--retention-interval", "--retention-review-history", "--retention-job-history",
        "--retention-diagnostics", "--retention-review-internals", "--schema-migration-timeout",
        "--backup-max-bytes", "--restore-proof-health-file", "--merge-gate-config",
    }
    result=[]; index=0; seen=set()
    while index < len(current):
        value=current[index]; index+=1
        if value == "--":
            raise ValueError("cannot change page pictures after an argument terminator")
        name, eq, inline=value.partition("=")
        canonical="--"+name.lstrip("-")
        if name not in (canonical,canonical[1:]) or canonical not in flags:
            result.append(value)
            if name in (canonical, canonical[1:]) and canonical in value_options and not eq:
                if index == len(current):
                    raise ValueError("missing existing Controller option value")
                result.append(current[index])
                index += 1
            continue
        if canonical in seen: raise ValueError("duplicate page picture option")
        seen.add(canonical)
        if canonical == "--page-pictures-enabled":
            # Match strconv.ParseBool, which Go's flag.BoolVar uses.
            if eq and inline not in ("1", "t", "T", "TRUE", "true", "True", "0", "f", "F", "FALSE", "false", "False"):
                raise ValueError("invalid page picture enable value")
        elif not eq:
            if index == len(current) or current[index].startswith("-"): raise ValueError("missing page picture endpoint")
            index+=1
    if mode=="enable":
        result.extend([f"{k}={v}" for k,v in flags.items()])
    return result


def fixed_flag_args(current, mode, flags):
    """Set or remove only the given daemon flags at their fixed values."""
    if mode is None:
        return current
    if not isinstance(current, list) or not all(isinstance(value, str) for value in current):
        raise ValueError("invalid existing controller arguments")
    if mode not in ("enable", "disable"):
        raise ValueError("invalid Controller option mode")
    names = set(flags) | {flag[1:] for flag in flags}
    # Keep the daemon's non-boolean options in sync with cmd/fcd/main.go:
    # Go's flag parser consumes their next token even if it looks like a flag.
    value_names = CONTROLLER_VALUE_NAMES
    result, index = [], 0
    while index < len(current):
        flag, equals, _ = current[index].partition("=")
        index += 1
        if flag not in names:
            result.append(current[index - 1])
            if flag in value_names and not equals:
                if index == len(current):
                    raise ValueError("missing value of an existing Controller option")
                result.append(current[index])
                index += 1
        elif not equals:
            if index == len(current):
                raise ValueError("missing value of an existing Controller option")
            index += 1
    if mode == "enable":
        if "--" in result:
            raise ValueError("cannot enable a Controller option after an argument terminator")
        for flag, value in flags.items():
            result.extend([flag, value])
    return result


# Project names can occupy 1200 JSON bytes after Go's HTML escaping. Seven
# complete project rows plus a 4096-byte cursor fit the 16 KiB operator cap.
IDLE_PROJECT_PAGE_SIZE = 7
IDLE_PROJECT_LIMIT = 32  # Keep the prior canonical single-page project budget.


def require_no_pending_reviews(api):
    """Drain counts local dispatches only; separately reject retained remote work."""
    base = f"/api/v1/projects?limit={IDLE_PROJECT_PAGE_SIZE}&include_archived=true"
    path = base
    project_ids = []
    seen_projects = set()
    seen_cursors = set()
    for _ in range((IDLE_PROJECT_LIMIT + IDLE_PROJECT_PAGE_SIZE - 1) // IDLE_PROJECT_PAGE_SIZE):
        page = api("GET", path)
        if (not isinstance(page, dict) or not isinstance(page.get("has_more"), bool)
                or not isinstance(page.get("items"), list)
                or len(page["items"]) > IDLE_PROJECT_PAGE_SIZE
                or len(project_ids) + len(page["items"]) > IDLE_PROJECT_LIMIT):
            raise RuntimeError("could not verify the complete project set before replacement")
        for project in page["items"]:
            project_id = project.get("id") if isinstance(project, dict) else None
            if (not isinstance(project_id, str) or not re.fullmatch(r"project_[0-9a-f]{32}", project_id)
                    or project_id in seen_projects):
                raise RuntimeError("could not verify project identity before replacement")
            seen_projects.add(project_id)
            project_ids.append(project_id)
        if not page["has_more"]:
            if "cursor" in page:
                raise RuntimeError("unexpected final project cursor before replacement")
            break
        cursor = page.get("cursor")
        if (not page["items"] or not isinstance(cursor, str) or not cursor.strip()
                or len(cursor) > 4096 or cursor in seen_cursors):
            raise RuntimeError("could not verify the project continuation before replacement")
        seen_cursors.add(cursor)
        path = base + "&" + urllib.parse.urlencode({"cursor": cursor})
    else:
        raise RuntimeError("could not verify the complete project set within the page limit before replacement")
    if not project_ids:
        raise RuntimeError("could not verify the complete project set before replacement")
    for project_id in project_ids:
        operations = api("GET", f"/api/v1/projects/{project_id}/reviews/operations?status=pending&limit=1")
        if (not isinstance(operations, dict) or operations.get("project_id") != project_id
                or operations.get("has_more") is not False or operations.get("items") != []):
            raise RuntimeError("pending review work is present or unverified; replacement was not attempted")


def controller_tmp_empty_dir(template_spec, container_name):
    """Select only the existing whole-disk emptyDir at the Controller's /tmp."""
    matching_containers = [c for c in template_spec.get("containers", []) if c.get("name") == container_name]
    if len(matching_containers) != 1:
        raise ValueError("expected exactly one Controller container")
    mounts = [m for m in matching_containers[0].get("volumeMounts", []) if m.get("mountPath") == "/tmp"]
    if (len(mounts) != 1 or not mounts[0].get("name") or mounts[0].get("readOnly")
            or mounts[0].get("subPath") or mounts[0].get("subPathExpr")):
        raise ValueError("expected exactly one writable whole-volume Controller /tmp mount")
    volumes = [v for v in template_spec.get("volumes", []) if v.get("name") == mounts[0]["name"]]
    if len(volumes) != 1 or not isinstance(volumes[0].get("emptyDir"), dict):
        raise ValueError("Controller /tmp must use an existing emptyDir")
    empty_dir = volumes[0]["emptyDir"]
    if empty_dir.get("medium", "") != "":
        raise ValueError("Controller /tmp emptyDir is not disk-backed")
    return empty_dir


def detached_coderabbit_bindings(template_spec, container_name, volume_name):
    """Prepare removal of just one verified legacy executable host file mount."""
    volumes = template_spec.get("volumes", [])
    matched = [v for v in volumes if v.get("name") == volume_name]
    if len(matched) != 1 or set(matched[0]) != {"name", "hostPath"} or matched[0]["hostPath"].get("type") != "File":
        raise ValueError("legacy CodeRabbit volume is not the expected host file")
    references = []
    for group in ("containers", "initContainers", "ephemeralContainers"):
        for container in template_spec.get(group, []):
            for field in ("volumeMounts", "volumeDevices"):
                for binding in container.get(field, []):
                    if binding.get("name") == volume_name or (
                            group == "containers" and container.get("name") == container_name
                            and binding.get("mountPath") == "/coderabbit"):
                        references.append((group, container.get("name"), field, binding))
    expected = ("containers", container_name, "volumeMounts",
                {"name": volume_name, "mountPath": "/coderabbit", "readOnly": True})
    if references != [expected]:
        raise ValueError("legacy CodeRabbit mount is not the sole expected read-only controller binding")
    selected = next(c for c in template_spec["containers"] if c["name"] == container_name)
    return ([m for m in selected["volumeMounts"] if m["name"] != volume_name],
            [v for v in volumes if v["name"] != volume_name])


def running_image_digests(pods, container):
    """Return only pullable digest identities for the selected live containers."""
    digests = set()
    for pod in pods:
        status = pod.get("status") or {}
        if status.get("phase") in ("Succeeded", "Failed"):
            continue
        entries = [entry for entry in (status.get("containerStatuses") or [])
                   if entry.get("name") == container]
        if status.get("phase") != "Running" or len(entries) != 1:
            return set()
        selected = entries[0]
        if not isinstance((selected.get("state") or {}).get("running"), dict):
            return set()
        image = selected.get("imageID")
        if not isinstance(image, str):
            return set()
        image = image.removeprefix("docker-pullable://")
        # A bare runtime content ID is not necessarily a registry manifest.
        if not re.fullmatch(r"(?:[a-z0-9]+(?:[.-][a-z0-9]+)*(?::[0-9]+)?/)?"
                            r"[a-z0-9]+(?:[._-]+[a-z0-9]+)*"
                            r"(?:/[a-z0-9]+(?:[._-]+[a-z0-9]+)*)*@sha256:[a-f0-9]{64}", image):
            return set()
        digests.add(image)
    return digests


def catalog_probe(pod, controller, check_pod, catalog, staged):
    """Project the effective identity and visible catalog mount into the probe.

    This checks the catalog in its selected mount, not separately mounted
    credential paths. A successful probe is not proof of those other mounts.
    """
    check = check_pod["containers"][0]
    pod_identity = pod.get("securityContext") or {}
    identity = {**pod_identity, **(controller.get("securityContext") or {})}
    for key in ("runAsUser", "runAsGroup"):
        if key in identity:
            check["securityContext"][key] = identity[key]
    groups = list(pod_identity.get("supplementalGroups") or [])
    if pod_identity.get("fsGroup") is not None:
        groups.append(pod_identity["fsGroup"])
    if groups:
        # Grant the same group membership without changing volume ownership.
        check_pod["securityContext"] = {"supplementalGroups": sorted(set(groups))}
    mounts = [m for m in controller.get("volumeMounts", []) if catalog.is_relative_to(m["mountPath"])]
    if not mounts:
        raise RuntimeError("the review catalog is not on a controller mount; live admission is unchanged")
    mount = dict(max(mounts, key=lambda m: len(PurePosixPath(m["mountPath"]).parts)), readOnly=True)
    volume, = (dict(v) for v in pod["volumes"] if v["name"] == mount["name"])
    if staged:
        if catalog != PurePosixPath(mount["mountPath"]):
            catalog = catalog.with_name(catalog.name + ".next")
        elif mount.get("subPath"):
            mount["subPath"] += ".next"
        else:
            volume["hostPath"] = dict(volume["hostPath"], path=volume["hostPath"]["path"] + ".next")
    check["volumeMounts"] = [mount]
    check_pod["volumes"] = [volume]
    return catalog


def catalog_probe_failure(catalog, controller, check):
    """Describe the isolated probe's coverage without inspecting credential references."""
    message = "the new image cannot load " + str(catalog) + " as the controller's user"
    probe_paths = {mount.get("mountPath") for mount in check.get("volumeMounts", [])}
    if any(mount.get("mountPath") not in probe_paths for mount in controller.get("volumeMounts", [])):
        message += ("; the isolated catalog probe only receives its catalog mount, so credential references "
                    "on separate controller mounts are outside this preflight's coverage")
    return message + "; live admission is unchanged"


def switch_staged_catalog(catalog):
    """Rename the prepared `<catalog>.next` over the live review catalog. The
    old daemon keeps the catalog it loaded at startup."""
    os.replace(catalog.with_name(catalog.name + ".next"), catalog)
    fd = os.open(catalog.parent, os.O_RDONLY)
    try:
        os.fsync(fd)
    finally:
        os.close(fd)


def require_compatible_prestop(containers):
    expected = {"sleep": {"seconds": PRE_STOP_SECONDS}}
    for container in containers:
        lifecycle = container.get("lifecycle", {})
        if not isinstance(lifecycle, dict) or ("preStop" in lifecycle and lifecycle["preStop"] != expected):
            raise RuntimeError("unsupported existing container preStop handler; live admission is unchanged")


def main():
    custody_fds = rollout_custody_fds()
    artifact_lease_options()
    p = argparse.ArgumentParser(description=__doc__)
    p.add_argument("--image", required=True, help="Registry image with immutable sha256 digest")
    p.add_argument("--source-revision", required=True, help="Full source commit recorded by the publication run")
    p.add_argument("--url", required=True, help="Existing controller HTTPS origin (loopback HTTP also accepted)")
    p.add_argument("--instance-id", required=True)
    p.add_argument("--credential-file", required=True, type=Path, help="Private global administrator credential on this host")
    p.add_argument("--namespace", default="firecontroller")
    p.add_argument("--deployment", default="firecontroller")
    p.add_argument("--container", default="controller")
    p.add_argument("--context")
    p.add_argument("--drain-seconds", type=int, default=DEFAULT_DRAIN_SECONDS)
    p.add_argument("--recover-crashloop", action="store_true", help="replace a verified offline, crash-looping Controller")
    p.add_argument("--kubectl", nargs="+", default=["kubectl"], help="Command prefix, for example --kubectl k3s kubectl")
    p.add_argument("--memory-limit", help="Controller container memory limit to apply with the image, for example 1Gi")
    p.add_argument("--retention-mode", choices=["dry-run", "enabled"])
    p.add_argument("--detach-coderabbit-mount", help="remove the named legacy executable-only /coderabbit bind with the managed image")
    p.add_argument("--tmp-size-limit", help="size of the existing disk-backed Controller /tmp emptyDir; omit to preserve")
    p.add_argument("--require-idle", action="store_true", help="avoid backup cancellation and refuse forced replacement")
    p.add_argument("--backup-max-bytes", type=int, help="managed local backup byte budget; omit to preserve current args")
    p.add_argument("--backup-keep", type=int, help="number of managed local backups to keep; omit to preserve current args")
    p.add_argument("--remote-mcp-mode", choices=["enable", "disable"], help="explicit MCP opt-in; enable only after staging the exact proxy location; omit to preserve current args")
    p.add_argument("--instance-health-mode", choices=["enable", "disable"], help="set the health push URL and restore-proof file flags; stage both host files first; omit to preserve current args")
    p.add_argument("--merge-gate-mode", choices=["enable", "disable"], help="set or remove the GitHub merge gate config flag; stage the host files first; omit to preserve current args")
    p.add_argument("--page-picture-mode", choices=["enable", "disable"], help="connect or disconnect the page picture service; apply its manifest first; omit to preserve current args")
    p.add_argument("--review-catalog", type=PurePosixPath, help="path of the review catalog inside the controller; image preflight loads it as the controller's user using the selected catalog mount only; separate credential mounts are not qualified by this probe")
    p.add_argument("--switch-review-catalog", type=Path, help="host path of the review catalog: check its staged .next instead and rename that into place just before the replacement")
    args = p.parse_args()
    if args.switch_review_catalog is not None and (args.review_catalog is None or not custody_fds):
        p.error("switching the review catalog requires its path and the guarded host deployment path")
    if args.recover_crashloop and not custody_fds:
        p.error("crash recovery requires the guarded host deployment path")
    if args.detach_coderabbit_mount and (not args.require_idle or not custody_fds or not re.fullmatch(r"[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?", args.detach_coderabbit_mount)):
        p.error("detaching CodeRabbit requires an exact volume name and guarded idle host custody")
    if args.require_idle and args.recover_crashloop:
        p.error("idle rollout is incompatible with crash-loop recovery")
    if args.tmp_size_limit is not None and not re.fullmatch(r"[1-9][0-9]{0,5}(Mi|Gi)", args.tmp_size_limit):
        p.error("tmp size limit must look like 512Mi or 1Gi")
    if args.memory_limit is not None and not re.fullmatch(r"[1-9][0-9]{0,5}(Mi|Gi)", args.memory_limit):
        p.error("memory limit must look like 512Mi or 1Gi")
    if not re.fullmatch(r"[a-z0-9][a-z0-9./:_-]*@sha256:[0-9a-f]{64}", args.image) or not re.fullmatch(r"[0-9a-f]{40}", args.source_revision) or not 0 <= args.drain_seconds <= 3600:
        p.error("use an immutable image digest and a drain window from 0 through 3600 seconds")
    origin = urllib.parse.urlsplit(args.url)
    if origin.username or origin.password or origin.query or origin.fragment or origin.path not in ("", "/") or not origin.hostname or origin.scheme != "https" and not (origin.scheme == "http" and origin.hostname in ("127.0.0.1", "::1", "localhost")):
        p.error("url must be an HTTPS origin or loopback HTTP origin")
    if args.remote_mcp_mode == "enable":
        remote_mcp_args([], "enable", args.url)  # Refuse HTTP before credentials or external actions.
    if args.backup_max_bytes is not None and not 0 < args.backup_max_bytes <= MANAGED_BACKUP_LIMITS["--backup-max-bytes"]:
        p.error("managed backup byte budget must be from 1 through 1099511627776")
    # Credentials are neither command arguments nor printed diagnostic material.
    credential = args.credential_file.read_text().strip()
    if not credential or len(credential) > 256 or any(c.isspace() for c in credential):
        p.error("invalid administrator credential file")
    opener = urllib.request.build_opener(urllib.request.ProxyHandler({}), NoRedirect)

    def api(method, path):
        request = urllib.request.Request(args.url.rstrip("/") + path, method=method,
            data=b"{}" if method == "POST" else None,
            headers={"Authorization": "Bearer " + credential, "X-FC-Instance": args.instance_id, "Content-Type": "application/json"})
        try:
            with opener.open(request, timeout=5) as response:
                body = response.read(16385)
                if len(body) > 16384:
                    raise ValueError("oversized operator response")
                return json.loads(body)
        except urllib.error.HTTPError as exc:
            failure = OperatorUnavailable if exc.code in (502, 503, 504) else RuntimeError
            raise failure("operator request failed with HTTP " + str(exc.code)) from None
        except (urllib.error.URLError, TimeoutError):
            raise OperatorUnavailable("operator connection failed; inspect the same deployment before retrying") from None

    k = args.kubectl + (["--context", args.context] if args.context else []) + ["-n", args.namespace]

    def command(arguments, timeout=30):
        result = subprocess.run(k + arguments, capture_output=True, text=True, timeout=timeout, **artifact_lease_options())
        if result.returncode:
            raise RuntimeError("Kubernetes operation failed; inspect deployment status before retrying")
        return result.stdout

    deployment = json.loads(command(["get", "deployment", args.deployment, "-o", "json"]))
    strategy = deployment["spec"].get("strategy", {})
    handover = strategy == HANDOVER_STRATEGY
    if deployment["spec"].get("replicas") != 1 or not (strategy == {"type": "Recreate"} or handover):
        p.error("deployment must have one replica and a Recreate or zero-gap handover strategy")
    containers = deployment["spec"]["template"]["spec"]["containers"]
    if sum(c["name"] == args.container for c in containers) != 1:
        p.error("selected controller container is unavailable")
    require_compatible_prestop(containers)
    selected = next(c for c in containers if c["name"] == args.container)
    tmp_volume = (controller_tmp_empty_dir(deployment["spec"]["template"]["spec"], args.container)
                  if args.tmp_size_limit is not None else None)
    replacements = (detached_coderabbit_bindings(deployment["spec"]["template"]["spec"], args.container, args.detach_coderabbit_mount)
                    if args.detach_coderabbit_mount is not None else None)
    desired_args = remote_mcp_args(selected.get("args", []), args.remote_mcp_mode, args.url)
    desired_args = retention_args(desired_args, args.retention_mode)
    desired_args = fixed_flag_args(desired_args, args.instance_health_mode, HEALTH_FLAGS)
    desired_args = managed_backup_args(desired_args, "--backup-max-bytes", args.backup_max_bytes)
    desired_args = managed_backup_args(desired_args, "--backup-keep", args.backup_keep)
    desired_args = fixed_flag_args(desired_args, args.merge_gate_mode, MERGE_GATE_FLAGS)
    picture_mode = args.page_picture_mode
    desired_args = page_picture_args(desired_args, picture_mode)
    change_args = (args.backup_max_bytes is not None or args.backup_keep is not None or args.retention_mode is not None or args.remote_mcp_mode is not None
                   or args.instance_health_mode is not None or args.merge_gate_mode is not None
                   or picture_mode is not None)
    if not args.recover_crashloop:
        if api("GET", "/api/v1/instance").get("instance_id") != args.instance_id:
            p.error("unexpected service instance")
        api("GET", "/api/v1/operator/deployment-drain")  # Refuse unsupported old servers before changing anything.
    # Pull and start the image on the serving node before touching admission.
    # This pod has no live data, credentials, provider mounts or service token;
    # the target image also gets the mount that holds its review catalog, read-only.
    labels = deployment["spec"]["selector"]["matchLabels"]
    selector = ",".join(key + "=" + value for key, value in labels.items())
    def selected_pods():
        return json.loads(command(["get", "pods", "-l", selector, "-o", "json"]))["items"]

    pods = selected_pods()
    if args.recover_crashloop:
        require_crashloop(api, deployment, pods, args.container)
    nodes = {pod["spec"].get("nodeName") for pod in pods if pod.get("status", {}).get("phase") == "Running"}
    if len(nodes) != 1 or None in nodes:
        p.error("select a deployment with one current serving node")
    node = next(iter(nodes))
    lock_probe = "if /fcd " + DAEMON_LOCK_CAPABILITY + " >/dev/null 2>&1; then echo " + LOCK_MARK + "1; else echo " + LOCK_MARK + "0; fi"

    def check_image(image, preflight, catalog=None, options=()):
        """Run a disposable pod of image; report whether its fcd takes the daemon lock.
        Options are the arguments that its fcd must know from the help that preflight prints."""
        name = "fc-image-check-" + uuid.uuid4().hex[:12]
        spec = {
            "apiVersion": "v1", "kind": "Pod",
            "metadata": {"name": name},
            "spec": {
                "nodeName": node, "restartPolicy": "Never",
                "automountServiceAccountToken": False, "activeDeadlineSeconds": 90,
                "terminationGracePeriodSeconds": 5,
                "imagePullSecrets": deployment["spec"]["template"]["spec"].get("imagePullSecrets", []),
                "containers": [{
                    "name": "check", "image": image,
                    "command": ["/bin/sh", "-ec", preflight + "; " + lock_probe],
                    "securityContext": {"runAsUser": 65532, "runAsGroup": 65532, "runAsNonRoot": True,
                        "readOnlyRootFilesystem": True, "allowPrivilegeEscalation": False,
                        "capabilities": {"drop": ["ALL"]}, "seccompProfile": {"type": "RuntimeDefault"}},
                    "resources": {"requests": {"cpu": "10m", "memory": "32Mi"}, "limits": {"cpu": "1", "memory": "128Mi"}},
                }],
            },
        }
        if catalog is not None:
            # The user, mount and path the replacement will have: root on the
            # host can read a file that the controller cannot, and the catalog
            # names credential files beside it.
            check = spec["spec"]["containers"][0]
            catalog = catalog_probe(deployment["spec"]["template"]["spec"], selected, spec["spec"],
                                    catalog, args.switch_review_catalog is not None)
            check["command"][-1] += ("; if /fcd catalog-check --review-catalog " + shlex.quote(str(catalog)) + " >/dev/null; then echo "
                                     + CATALOG_MARK + "1; else echo " + CATALOG_MARK + "0; fi")
        try:
            created = subprocess.run(k + ["create", "-f", "-"], input=json.dumps(spec), text=True, capture_output=True, timeout=30, **artifact_lease_options())
            if created.returncode:
                raise RuntimeError("image preflight could not start; live admission is unchanged")
            command(["wait", "--for=jsonpath={.status.phase}=Succeeded", "pod/" + name, "--timeout=95s"], timeout=100)
            output = command(["logs", "pod/" + name, "-c", "check"])
            lines = output.splitlines()
            missing = missing_options(options, output)
            if missing:
                raise RuntimeError("the new image does not know " + ", ".join("--" + option for option in missing) + "; live admission is unchanged")
            if catalog is not None and CATALOG_MARK + "1" not in lines:
                raise RuntimeError(catalog_probe_failure(catalog, selected, check))
            marks = [line for line in lines if line.startswith(LOCK_MARK)]
            if len(marks) != 1 or marks[0] not in (LOCK_MARK + "0", LOCK_MARK + "1"):
                raise RuntimeError("image preflight did not report its daemon lock capability; live admission is unchanged")
            return marks[0] == LOCK_MARK + "1"
        finally:
            command(["delete", "pod", name, "--ignore-not-found", "--timeout=30s"], timeout=35)

    preflight = "git --version >/dev/null; /fcd --help 2>&1"
    if replacements is not None:
        preflight += "; /coderabbit --version >/dev/null 2>&1"
    started = time.monotonic()
    target_locks = check_image(args.image, preflight, args.review_catalog, desired_args)
    # A successor may start beside the old pod only if both daemons take the
    # lock. Check what actually runs, not the template: a manual rollback
    # (kubectl rollout undo) can leave an older image under the rolling strategy.
    running_lock = False
    if handover and target_locks:
        running = running_image_digests(pods, args.container)
        running_lock = bool(running) and all(check_image(image, "true") for image in sorted(running))
    beside = handover and target_locks and running_lock
    seconds = {"image_preflight": round(time.monotonic() - started, 2)}
    began, replacing = False, False
    followers = []
    try:
        started = time.monotonic()
        if args.recover_crashloop:
            require_crashloop(api, deployment, selected_pods(), args.container)
            forced = False
        else:
            began = True  # A lost POST response may still have started the drain.
            api("POST", "/api/v1/operator/deployment-drain")
            forced = wait_for_drain(lambda: api("GET", "/api/v1/operator/deployment-drain"), args.drain_seconds)
        if args.require_idle:
            if forced:
                raise RuntimeError("Controller review work did not drain; replacement was not attempted")
            require_no_pending_reviews(api)
        seconds["drain"] = round(time.monotonic() - started, 2)
        started = time.monotonic()
        # Prevent changing a deployment that another operator changed while we waited.
        deployment["spec"]["template"]["spec"]["terminationGracePeriodSeconds"] = 90
        if not beside:
            # A rollback to an image without the lock, or a running image
            # without it, stops the old pod before the new one starts.
            deployment["spec"]["strategy"] = {"type": "Recreate"}
        for c in containers:
            # Every container keeps serving until the ingress drops the pod.
            c.setdefault("lifecycle", {}).setdefault("preStop", {"sleep": {"seconds": PRE_STOP_SECONDS}})
            if c["name"] == args.container:
                c["image"] = args.image
                c["imagePullPolicy"] = "IfNotPresent"
                # Keep the daemon's last fatal diagnostic in the pod status after
                # a crash restart; container logs go with the replaced container.
                c["terminationMessagePolicy"] = "FallbackToLogsOnError"
                if args.memory_limit:
                    c.setdefault("resources", {}).setdefault("limits", {})["memory"] = args.memory_limit
                if change_args:
                    c["args"] = desired_args
        if replacements is not None:
            selected["volumeMounts"], deployment["spec"]["template"]["spec"]["volumes"] = replacements
        if tmp_volume is not None:
            tmp_volume["sizeLimit"] = args.tmp_size_limit
        annotations = deployment["spec"]["template"].setdefault("metadata", {}).setdefault("annotations", {})
        annotations["firecontroller.dev/source-commit"] = args.source_revision
        annotations["firecontroller.dev/image-reference"] = args.image
        annotations["firecontroller.dev/rollout-id"] = os.environ.get("FC_ROLLOUT_ID") or uuid.uuid4().hex
        annotations.pop("firecontroller.dev/binary-sha256", None)  # Old locally built binary provenance cannot describe this image.
        # The old daemon's stop is inside the handover pause; keep its timing
        # line, which leaves with the old pod's logs.
        for pod in pods:
            try:
                followers.append(subprocess.Popen(k + ["logs", "-f", "pod/" + pod["metadata"]["name"], "-c", args.container, "--since=1s"],
                                                  stdout=subprocess.PIPE, stderr=subprocess.DEVNULL, text=True, **artifact_lease_options()))
            except (OSError, KeyError):
                pass
        if args.switch_review_catalog is not None:
            # Every refusal above leaves the live catalog untouched. The host
            # deploy recorded this switch and undoes it if the release never arrives.
            switch_staged_catalog(args.switch_review_catalog)
        replacing = True  # A replace with a lost outcome must not resume old admission.
        # An in-flight replace must retain custody if this driver exits unexpectedly.
        result = subprocess.run(k + ["replace", "-f", "-"], input=json.dumps(deployment), text=True,
                                capture_output=True, timeout=30, **artifact_lease_options(custody_fds))
        if result.returncode:
            raise RuntimeError("replacement refused; inspect this deployment before cancelling drain or retrying")
        command(["rollout", "status", "deployment/" + args.deployment, "--timeout=120s"], timeout=130)
        current = json.loads(command(["get", "deployment", args.deployment, "-o", "json"]))
        installed = next(c for c in current["spec"]["template"]["spec"]["containers"] if c["name"] == args.container)
        if installed["image"] != args.image:
            raise RuntimeError("selected image changed during rollout")
        if change_args and installed.get("args", []) != desired_args:
            raise RuntimeError("selected Controller arguments changed during rollout")
        if replacements is not None and (
                any(m.get("mountPath") == "/coderabbit" for m in installed.get("volumeMounts", []))
                or any(v.get("name") == args.detach_coderabbit_mount for v in current["spec"]["template"]["spec"].get("volumes", []))):
            raise RuntimeError("legacy CodeRabbit bind was not removed from the live deployment")
        if args.tmp_size_limit is not None and controller_tmp_empty_dir(
                current["spec"]["template"]["spec"], args.container).get("sizeLimit") != args.tmp_size_limit:
            raise RuntimeError("selected Controller /tmp size changed during rollout")
        seconds["replace_and_rollout"] = round(time.monotonic() - started, 2)
        if target_locks and not beside:
            # The image now running takes the daemon lock: later rollouts can
            # start the successor beside it. The template is unchanged, so
            # this starts no rollout.
            resource_version = current.get("metadata", {}).get("resourceVersion")
            if not isinstance(resource_version, str) or not resource_version:
                raise RuntimeError("deployment resource version is required before strategy promotion")
            command(["patch", "deployment", args.deployment, "--type", "merge",
                     "-p", json.dumps({"metadata": {"resourceVersion": resource_version},
                                       "spec": {"strategy": HANDOVER_STRATEGY}})])
        started = time.monotonic()
        wait_for_recovery(lambda: (api("GET", "/api/v1/instance"), api("GET", "/api/v1/operator/deployment-drain")), args.instance_id)
        seconds["api_recovery"] = round(time.monotonic() - started, 2)
        shutdowns = []
        for follower in followers:
            try:
                out, _ = follower.communicate(timeout=10)
            except subprocess.TimeoutExpired:
                follower.kill()
                out, _ = follower.communicate(timeout=10)
            for line in (out or "").splitlines():
                _, marker, rest = line.partition(" INFO daemon_shutdown ")
                try:
                    event = json.loads(rest) if marker else None
                except ValueError:
                    continue
                if isinstance(event, dict):
                    shutdowns.append(event)
        receipt = {"state": "deployed", "image": args.image, "drain_deadline_reached": forced, "seconds": seconds,
                   "rollout": "handover" if beside else "recreate", "daemon_lock": target_locks,
                   "old_daemon_shutdown": shutdowns}
        if handover and not beside:
            receipt["recreate_reason"] = "target image without the daemon lock" if not target_locks else "running image without the daemon lock"
        if args.recover_crashloop:
            receipt["recovered_crashloop"] = True
        print(json.dumps(receipt))
    finally:
        for follower in followers:
            # Log collection is optional, but each follower owns an inherited lease.
            with suppress(OSError):
                if follower.poll() is None:
                    follower.kill()
            with suppress(OSError, subprocess.TimeoutExpired):
                follower.wait(timeout=10)
            if follower.stdout is not None:
                with suppress(OSError):
                    follower.stdout.close()
        if began and not replacing:
            api("DELETE", "/api/v1/operator/deployment-drain")


if __name__ == "__main__":
    main()
