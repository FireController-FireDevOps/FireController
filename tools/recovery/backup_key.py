#!/usr/bin/env python3
"""Keep what a restore needs beside the backups in each cloud: the key, a note and the set-up files.

The offsite copies are encrypted with a key that otherwise lives only in the
server's rclone.conf. This puts that key next to them, so signing in to one
cloud account is enough to restore. The set-up files are the ones around
FireController that hold no secrets; each is checked for secrets first. No
login is ever stored. Run on the backup host; all it writes there is its own result,
which FireController reads and turns into a health issue. See docs/offsite-backups.md.
"""
import argparse
import base64
import configparser
import datetime
import fcntl
import fnmatch
import io
import json
import os
import re
import selectors
import signal
import stat
import subprocess
import sys
import tempfile
import textwrap
import time
import uuid
import zipfile
from pathlib import Path
from urllib.parse import unquote, urlsplit

KEY, NOTE, SETUP = "backup-key.conf", "HOW-TO-RESTORE.txt", "set-up-files.zip"
NOTE_SINGLE_FETCH = "4. Save this as /PRIVATE/offsite.json:\n\n"
NOTE_SHARED_FETCH = "4. Choose exactly one backup selector below and save that object as /PRIVATE/offsite.json:\n\n"
NOTE_FETCH_END = "   Then fetch the newest backup and restore it (make the configuration private first):\n"
PRIOR_SINGLE_FETCH_END = "   Then fetch the newest backup and restore it:\n"
MAX_NOTE_BYTES, MAX_NOTE_SELECTORS = 1 << 20, 64
MAX_KEY_BYTES = 1 << 20
MAX_FETCH_BYTES = 16 << 10
MAX_LOCAL_BYTES = 4 << 20
MAX_SETUP_BYTES = 16 << 20
MAX_OMISSIONS = 16384
MAX_OMISSION_BYTES = 1 << 20
MAX_OUTPUT_BYTES = 16 << 20
# A folder of its own: rclone puts a new file meant for the top of a OneDrive
# connection's chosen folder at the top of the whole drive instead.
FOLDER = "how-to-restore"
# Settings of a cloud connection that say where it points, not who may use it.
PUBLIC = ("type", "provider", "region", "endpoint", "drive_type", "drive_id", "root_folder_id", "team_drive")
# Only rclone options used by crypt. Never carry unrelated login fields.
CRYPT_OPTIONS = {
    "type", "remote", "password", "password2", "filename_encryption", "directory_name_encryption",
    "filename_encoding", "suffix", "no_data_encryption", "strict_names", "pass_bad_blocks",
    "server_side_across_configs", "show_mapping",
}
ROOT = "/var/lib/firecontroller"
# How the last run went, for FireController to read.
RESULT = "var/lib/firecontroller/operator-health/backup-key.json"
# The set-up files, relative to the server's root folder. Nothing else is copied.
SYSTEMD_DROP_INS = "etc/systemd/system/firecontroller-*.d/*.conf"
SETUP_FILES = ("etc/systemd/system/firecontroller-*", SYSTEMD_DROP_INS, "etc/firecontroller/*.json")
LEGACY_DESTINATIONS = "var/lib/firecontroller/operator-offsite-v1/*/offsite.json"
KINDS = "deployments,services,ingresses,configmaps,networkpolicies,persistentvolumeclaims"
OPTIONAL_KINDS = ("certificates.cert-manager.io", "ingressroutes.traefik.io", "middlewares.traefik.io")
CLUSTER_KINDS = ("clusterissuers.cert-manager.io",)
BUILTIN_RESOURCES = {"deployments.apps", "services", "ingresses.networking.k8s.io", "configmaps",
                     "networkpolicies.networking.k8s.io", "persistentvolumeclaims"}
# Made by the cluster, different after every change and useless on another server.
SERVER_MADE = ("creationTimestamp", "generation", "managedFields", "resourceVersion", "uid")
SERVER_NOTES = ("kubectl.kubernetes.io/last-applied-configuration", "deployment.kubernetes.io/revision")
# Files whose values must never appear in a set-up file.
SECRET_FILES = ("operator-hosted-v1/*.token", "operator-hosted-v1/*.secret", "operator-hosted-v1/*.pem", "operator-hosted-v1/*.url",
                "operator-offsite-v1/*/rclone.conf", "operator-coderabbit-*/**/auth.json")
# Anchor the variable-length scheme/name prefixes at the start of their
# maximal ASCII run. Starting again after each hyphen would rescan the suffix
# quadratically. A scheme run still matches if it contains a lowercase letter,
# as the old unanchored pattern could start at any such letter in that run.
# For a name, consume at most its initial word or nonword segment to reach
# the earliest original word boundary; never retry the suffix at later ones.
LOOKS_SECRET = (
    ("a private key", r"-----BEGIN [A-Z ]*PRIVATE KEY"),
    ("a GitHub token", r"\b(?:gh[pousr]_[A-Za-z0-9]{30}|github_pat_[A-Za-z0-9_]{30})"),
    ("an AWS key", r"\b(?:AKIA|ASIA)[A-Z0-9]{16}\b"),
    # Check the two segments once per maximal run. Within the first,
    # an interior word boundary (e.g. after a hyphen) still counts.
    ("a login token", r"(?<![A-Za-z0-9_-])(?=[A-Za-z0-9_-]{13,}\.[A-Za-z0-9_-]{10,}\.)"
                      r"[A-Za-z0-9_-]*\beyJ[A-Za-z0-9_-]{10}|(?i:\bbearer\s+[A-Za-z0-9._~+/-]{16,})"),
    ("a password in an address", r"(?<![a-z0-9+.-])(?=[a-z0-9+.-]*[a-z])[a-z0-9+.-]+://[^/\s:@\"']*:[^/\s@\"']+@"),
)
# Require a plausible value before looking for digits. The digit can be
# anywhere before the next quote or whitespace, even after punctuation.
NAMED_VALUE = re.compile(r"(?i)(?<![a-z0-9_.-])[\"']?(?:(?=\b)|[a-z0-9_]+(?=[.-])|[.-]+(?=[a-z0-9_]))\b[a-z0-9_.-]*(?:password|passwd|secret|secret[_-]?key|token|api[_-]?key|private[_-]?key)[\"']?\s*[:=]\s*[\"']?(?=[A-Za-z0-9+_=-][A-Za-z0-9+/_=.-]{15})")
DIGIT_OR_END = re.compile(r"[0-9\s\"']")


def named_value_with_digit(text):
    checked = 0
    for match in NAMED_VALUE.finditer(text):
        if match.end() < checked:
            continue
        stop = DIGIT_OR_END.search(text, match.end())
        if stop is None:
            return False
        if stop[0].isdigit():
            return True
        # Do not rescan a digit-free span for another name inside it.
        checked = stop.end()
    return False


class InterruptedRun(SystemExit):
    """A termination or hangup signal requested orderly process exit."""


class Failed(Exception):
    pass


class RetryableFailed(Failed):
    """A remote operation or verification failed and can be tried again."""


class SelectedDestinationUnavailable(Failed):
    """Setup cannot be screened; the exact destination still gets its own check."""

    def __init__(self, path):
        super().__init__("selected destination settings could not be read")
        self.path = path


class KubernetesQueryFailed(RetryableFailed):
    """A kubectl GET exited unsuccessfully, distinct from invalid returned data."""


def rclone_parser():
    # Every INI section names a separate rclone remote, even [DEFAULT].
    # No remote may supply implicit values (including login credentials)
    # to another. None cannot match a textual section name.
    parser = configparser.RawConfigParser(default_section=None)
    parser.optionxform = str
    return parser


def sections(text):
    parser = rclone_parser()
    parser.read_string(text)
    return parser


def section_text(name, values):
    parser = rclone_parser()
    parser[name] = values
    out = io.StringIO()
    parser.write(out)
    return out.getvalue().strip() + "\n"


def values(text):
    """The long strings in a secret file that are not plain words."""
    return {v for v in re.findall(r"[A-Za-z0-9+/_=.~-]{16,}", text.replace("\\/", "/")) if re.search("[0-9]", v) and re.search("[A-Za-z]", v)}


# A literal with a secret name is private regardless of its alphabet or size.
# File/Ref suffixes name references, not secret values.
# Short "pass" names need a component boundary, unlike a compound password
# name, so ordinary names such as "bypass" and "compass" remain usable.
SECRET_NAME = (r"(?:[a-z0-9_.-]*(?:password[0-9]*|passwd|secret|secret[_-]?key|token|api[_-]?key|private[_-]?key|access[_-]?key(?:[_-]?id)?)"
               r"|(?:[a-z0-9_.-]*[_.-])?pass(?:phrase)?)")
NAMED_SECRET = re.compile(SECRET_NAME, re.IGNORECASE)
SECRET_OPTION_NAME = r"-{1,2}" + SECRET_NAME
SECRET_OPTION = re.compile(SECRET_OPTION_NAME, re.IGNORECASE)
SECRET_VALUE = r"(?:\"[^\"\r\n]+\"|'[^'\r\n]+'|[^\s\"'{}\[\],]+)"
ASSIGNED_SECRET = re.compile(
    r"(?i)(?<![a-z0-9_.-])" + SECRET_NAME + r"[\"']?[ \t]*[:=][ \t]*" + SECRET_VALUE
)
SPACE_SECRET = re.compile(
    r"(?i)(?<![a-z0-9_.-])" + SECRET_OPTION_NAME + r"[\"']?[ \t]+" + SECRET_VALUE
)


# Dependency-free screening of adjacent scalar fields in YAML block mappings.
# The second field must be in the same column, without a new list item marker.
YAML_PAIR_FIELD = re.compile(
    r"""^(?P<indent> *)(?P<item>- +)?(?P<quote>["']?)(?P<field>name|value)(?P=quote)[ \t]*:[ \t]*(?P<body>.*)$"""
)
YAML_SECRET_NAME = re.compile(
    r"""(?i)^(?P<quote>["']?)""" + SECRET_NAME + r"""(?P=quote)(?:[ \t]+#.*)?[ \t]*$"""
)


def yaml_named_pair(text):
    """Recognize adjacent literal name/value fields in either order, not general YAML."""
    if "\n" not in text and "\r" not in text:
        return False
    prior = None
    for line in text.splitlines():
        if not line.strip() or line.lstrip().startswith("#"):
            continue
        field = YAML_PAIR_FIELD.fullmatch(line)
        if field is None:
            prior = None
            continue
        column = len(field["indent"]) + len(field["item"] or "")
        key, body = field["field"], field["body"]
        if prior is not None and not field["item"] and prior[0] == column and prior[1] != key:
            name, value = (body, prior[2]) if key == "name" else (prior[2], body)
            literal = value.strip()
            if (YAML_SECRET_NAME.fullmatch(name) and literal and not literal.startswith("#")
                    and not re.fullmatch(r"""(?:''|"")(?:[ \t]+#.*)?""", literal)):
                return True
        prior = column, key, body
    return False


def named_secret_values(data):
    """Literal credentials in JSON, including Kubernetes name/value env pairs."""
    if isinstance(data, dict):
        for name, value in data.items():
            if NAMED_SECRET.fullmatch(name) and isinstance(value, (str, int, float)) and not isinstance(value, bool):
                if str(value).strip():
                    yield str(value)
            yield from named_secret_values(value)
        name, value = data.get("name"), data.get("value")
        if isinstance(name, str) and NAMED_SECRET.fullmatch(name) and isinstance(value, str) and value.strip():
            yield value
    elif isinstance(data, list):
        # Kubernetes command/args arrays contain separate option and value
        # strings; a file selector has a different name, not a secret suffix.
        for option, value in zip(data, data[1:]):
            if isinstance(option, str) and SECRET_OPTION.fullmatch(option) and isinstance(value, str) and value.strip():
                yield value
        for value in data:
            yield from named_secret_values(value)


def secret_file_values(path, text):
    """Retain private values using the format of each known credential file."""
    text = text.strip()
    if not text:
        return set()
    if path.suffix == ".url":
        # The host is public. The private URL contract requires a nonempty
        # HTTPS path and no query, userinfo or fragment (instancehealth).
        target = urlsplit(text)
        if (target.scheme != "https" or not target.hostname or target.username is not None
                or target.query or target.fragment or not target.path.strip("/")
                or any(c.isspace() for c in text)):
            return set()
        decoded = unquote(target.path).strip("/")
        if not decoded:
            return set()
        return {text, target.path.strip("/"), decoded} | values(target.path) | values(decoded)
    if path.suffix in (".token", ".secret"):
        return {text} | values(text)
    if path.suffix == ".pem":
        # Private key body lines are base64, not necessarily mixed letters
        # and digits. Do not treat the generic BEGIN/END labels as secrets.
        match = re.fullmatch(r"-----BEGIN ([A-Z ]*PRIVATE KEY)-----[ \t]*\r?\n(.+)\r?\n-----END \1-----", text, re.DOTALL)
        if not match:
            return set()
        return {line.strip() for line in match[2].splitlines() if line.strip()} | values(match[2])
    if path.name == "rclone.conf":
        return rclone_secret_values(text)
    if path.name == "auth.json":
        return credential_json_values(text) | values(text)
    return set()


def credential_json_values(text):
    try:
        return set(named_secret_values(json.loads(text)))
    except RecursionError:
        raise Failed("credential JSON exceeds the supported nesting") from None


def rclone_secret_values(text):
    """Read comparison values regardless of the operator-selected INI filename."""
    found = set()
    for section in sections(text).values():
        for name, value in section.items():
            if (name.lower() == "pass_bad_blocks" and section.get("type", "").lower() == "crypt"
                    and value.strip().lower() in ("true", "false")):
                continue
            if not re.search("pass|secret|token|key|client_id", name, re.IGNORECASE) or not value.strip():
                continue
            # OAuth tokens are stored as a JSON object in rclone's INI,
            # not a single opaque token. Exclude public metadata.
            if value.lstrip().startswith("{"):
                found.update(credential_json_values(value))
            else:
                found.add(value.strip())
            found.update(values(value))
    return found


def read_local(path):
    """Bound encoded bytes before decoding, preserving universal newlines."""
    with Path(path).open("rb") as source:
        body = source.read(MAX_LOCAL_BYTES + 1)
    if len(body) > MAX_LOCAL_BYTES:
        raise Failed("local recovery input exceeds the supported size")
    return body.decode("utf-8").replace("\r\n", "\n").replace("\r", "\n")


def read_local_json(path):
    try:
        return json.loads(read_local(path), object_pairs_hook=unique_json_object)
    except RecursionError:
        raise Failed("invalid settings: JSON nesting too deep") from None


def read_destination(path):
    config = read_local_json(path)
    if (not isinstance(config, dict) or not instance_id(config.get("instance_id"))
            or any(not isinstance(config.get(name), str)
                   or not config[name].strip() or "\x00" in config[name]
                   for name in ("rclone_config", "rclone_binary", "remote"))):
        raise Failed("invalid destination settings")
    return config


def matching_files(folder, pattern):
    """Walk the fixed recovery patterns without hiding directory read errors."""
    component, _, rest = pattern.partition("/")
    if "*" not in component:
        path = folder / component
        try:
            mode = path.stat().st_mode
        except FileNotFoundError:
            return  # Optional directory or filename absent.
        if rest and stat.S_ISDIR(mode):
            yield from matching_files(path, rest)
        elif not rest and stat.S_ISREG(mode):
            yield path
        return

    recursive = component == "**"
    if recursive:
        yield from matching_files(folder, rest)
    with os.scandir(folder) as entries:
        for entry in entries:
            if not fnmatch.fnmatchcase(entry.name, component):
                continue
            path = folder / entry.name
            if rest:
                if entry.is_dir(follow_symlinks=not recursive):
                    yield from matching_files(path, pattern if recursive else rest)
            elif entry.is_file():
                yield path


def secrets(root, paths=()):
    """Every recognized secret value on this server, to look for in the set-up files."""
    found = set()
    # Follow only the existing selection (batch or --only), never other JSON
    # files or paths supplied by remote content. These files are comparison
    # inputs, not new setup archive members.
    for path in paths:
        try:
            config = read_destination(path)
            text = read_local(config["rclone_config"])
        except (OSError, Failed, KeyError, ValueError, configparser.Error):
            raise SelectedDestinationUnavailable(path) from None
        here = rclone_secret_values(text)
        if not here:
            raise Failed("no comparison values found in a selected destination's credential file")
        found |= here
    for pattern in SECRET_FILES:
        for path in matching_files(root, ROOT[1:] + "/" + pattern):
            here = secret_file_values(path, read_local(path))
            if not here:
                raise Failed("found nothing to check for in a comparison file")
            found |= here
    return found


def json_text_values(data):
    """Decoded string values, so JSON escaping cannot hide a private value."""
    if isinstance(data, str):
        yield data
    elif isinstance(data, dict):
        for name, value in data.items():
            yield name
            yield from json_text_values(value)
    elif isinstance(data, list):
        for value in data:
            yield from json_text_values(value)


def matches_known(value, text):
    # A one-to-three-character secret can occur by chance inside ordinary
    # words or file names. Compare such values at identifier boundaries
    # (including quoted scalars and URI path segments), not arbitrary
    # substrings. Longer values, including complete URLs, retain the
    # conservative substring check even when embedded in another string.
    if len(value) <= 3:
        return re.search(r"(?<![\w.-])" + re.escape(value) + r"(?![\w.-])", text) is not None
    return value in text


def address_token(text):
    # Consume each run once, even if it contains many embedded URLs.
    # A nested URL can start a new query inside a parameter value.
    for match in re.finditer(r"""https?://([^\s"']+)""", text):
        address = match[1]
        if re.search(r"https?://(?:[^/]*\.)?(?:ntfy\.sh|hc-ping\.com)/.", match[0]):
            return True
        _, _, query = address.partition("?")
        start = 0
        for end in re.finditer(r"[?&=]", query):
            if (end[0] == "=" and end.end() < len(query) and query[end.end()] != "&" and
                    re.search(r"(?i)token|key|secret|sig|auth", query[start:end.start()])):
                return True
            start = end.end()
        for segment in re.finditer(r"/([A-Za-z0-9_-]{20,})", address):
            if re.search("[0-9]", segment[1]) and re.search("[a-zA-Z]", segment[1]):
                return True
    return False


def looks_secret(text, known, named_view=None):
    """What in this text looks secret, in words, or None. Never the value."""
    named_text = text
    try:
        data = json.loads(text)
    except RecursionError:
        return "unreadable structured data"
    except ValueError:
        strings = named_strings = [text]
    else:
        try:
            strings = list(json_text_values(data))
            if named_view is not None:
                # The caller has identified exact reference fields in a typed
                # Kubernetes object. Only the named-field checks exclude them.
                named_text = json.dumps(named_view)
                named_strings = list(json_text_values(named_view))
                data = named_view
            else:
                named_strings = strings
            if any(named_secret_values(data)):
                return "a named secret"
        except RecursionError:
            return "unreadable structured data"
    if any(matches_known(value, candidate) for candidate in [text, *strings] for value in known):
        return "one of this server's own secrets"
    if any(ASSIGNED_SECRET.search(candidate) or SPACE_SECRET.search(candidate) or yaml_named_pair(candidate)
           for candidate in named_strings):
        return "a named secret"
    if any(address_token(candidate) for candidate in [text, *strings]):
        return "a token in an address"
    for what, pattern in LOOKS_SECRET:
        if any(re.search(pattern, candidate) for candidate in [text, *strings]):
            return what
    if any(named_value_with_digit(candidate) for candidate in [named_text, *named_strings]):
        return "a named secret"
    return None


def middleware_named_view(item):
    """Only typed Traefik basic/digest-auth Secret names are references."""
    if item["kind"] != "Middleware" or item.get("apiVersion") != "traefik.io/v1alpha1":
        return None
    spec = item.get("spec")
    if not isinstance(spec, dict):
        return None
    projected = dict(spec)
    for field in ("basicAuth", "digestAuth"):
        auth = spec.get(field)
        reference = auth.get("secret") if isinstance(auth, dict) else None
        # Kubernetes Secret names are DNS subdomains; do not exempt URLs,
        # arbitrary literal values, other fields, or another resource kind.
        if (isinstance(reference, str) and 0 < len(reference) <= 253
                and all(re.fullmatch(r"[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?", label)
                        for label in reference.split("."))):
            projected[field] = {name: value for name, value in auth.items() if name != "secret"}
    return dict(item, spec=projected)


def unique_json_object(pairs):
    result = {}
    for name, value in pairs:
        if name in result:
            raise ValueError("duplicate JSON key")
        result[name] = value
    return result


def embedded_json_problem(text, known, name="", level=0):
    """Screen setup JSON files and plausible nested JSON, without a parser dependency."""
    # Keep other plaintext formats on their existing scanner (for example,
    # an INI section is not a JSON array). Explicit JSON files must parse.
    candidate = name.lower().endswith(".json") or re.match(
        r'\s*(?:\{\s*(?:"|\}|$)|\[\s*(?:["\[{0-9\]-]|true\b|false\b|null\b|$))', text)
    if not candidate:
        return None
    if level >= 8 or len(text) > 1 << 20:
        return "unreadable structured data"
    try:
        data = json.loads(text, object_pairs_hook=unique_json_object)
        todo, count = [(data, 0)], 0
        while todo:
            value, depth = todo.pop()
            count += 1
            if depth > 64 or count > 100000:
                raise ValueError("structured data exceeds limits")
            if isinstance(value, dict):
                todo.extend((child, depth + 1) for child in value.values())
            elif isinstance(value, list):
                todo.extend((child, depth + 1) for child in value)
    except json.JSONDecodeError:
        # Only fall back to plaintext for a complete TOML array-of-tables
        # header. Valid nested JSON and explicit JSON files stay on this path.
        if not name.lower().endswith(".json") and re.match(
                r"\s*\[\[[ \t]*[A-Za-z0-9_-]+(?:\.[A-Za-z0-9_-]+)*[ \t]*\]\][ \t]*(?:#|\r?\n|$)", text):
            return None
        return "unreadable structured data"
    except (ValueError, RecursionError):
        return "unreadable structured data"
    problem = looks_secret(text, known)
    if problem:
        return problem
    if isinstance(data, (dict, list, str)):
        for child in json_text_values(data):
            problem = embedded_json_problem(child, known, level=level + 1)
            if problem:
                return problem
    return None


def bounded_output(command, *, limit, timeout, description, pass_fds=(), env=None):
    # Bound local buffering even if the remote command returns more than
    # requested. Stderr can contain private data and is never retained.
    deadline = time.monotonic() + timeout
    body = bytearray()
    with subprocess.Popen(command, stdout=subprocess.PIPE, stderr=subprocess.DEVNULL,
                          pass_fds=pass_fds, env=env) as process:
        try:
            with selectors.DefaultSelector() as selector:
                selector.register(process.stdout, selectors.EVENT_READ)
                while True:
                    remaining = deadline - time.monotonic()
                    if remaining <= 0 or not selector.select(remaining):
                        raise subprocess.TimeoutExpired(command, timeout)
                    part = os.read(process.stdout.fileno(), min(65536, limit + 1 - len(body)))
                    if not part:
                        break
                    body.extend(part)
                    if len(body) > limit:
                        raise Failed(description + " exceeds the supported size")
            process.wait(timeout=max(0, deadline - time.monotonic()))
        except BaseException:
            # Includes timeout and orderly SIGTERM/SIGHUP/SIGINT. Keep lock
            # inheritance until the child has stopped.
            process.kill()
            process.wait()
            raise
        return process.returncode, bytes(body)

def cluster(kubectl, args, allow_empty=False):
    code, body = bounded_output([*kubectl, *args, "-o", "json"], limit=MAX_OUTPUT_BYTES,
                                timeout=60, description="Kubernetes object list")
    if code:
        raise KubernetesQueryFailed("the Kubernetes objects could not be read (exit %d)" % code)
    items = []
    try:
        raw = json.loads(body, object_pairs_hook=unique_json_object)["items"]
        if not isinstance(raw, list):
            raise ValueError("invalid object list")
        for item in raw:
            meta = item["metadata"]
            if not isinstance(item["kind"], str) or not isinstance(meta["name"], str):
                raise ValueError("invalid object identity")
            if item["kind"] == "Secret" or meta["name"] == "kube-root-ca.crt":
                continue
            item.pop("status", None)
            for name in SERVER_MADE:
                meta.pop(name, None)
            for name in SERVER_NOTES:
                (meta.get("annotations") or {}).pop(name, None)
            items.append(item)
    except (ValueError, KeyError, TypeError, AttributeError, RecursionError):
        raise RetryableFailed("the Kubernetes objects could not be read (invalid response)") from None
    if not items and not allow_empty:
        raise Failed("there were no Kubernetes objects to copy")
    return sorted(items, key=lambda item: (item["kind"], item["metadata"]["name"]))


def available_resources(kubectl):
    # api-resources defaults to fresh, unfiltered server discovery. Do not
    # mistake a failed/partial/malformed response for an absent optional CRD.
    code, body = bounded_output([*kubectl, "api-resources", "-o", "name"], limit=MAX_OUTPUT_BYTES,
                                timeout=60, description="Kubernetes resource types")
    try:
        names = body.decode("utf-8").splitlines()
        if (code or not BUILTIN_RESOURCES.issubset(names)
                or len(set(names)) != len(names)
                or any(not re.fullmatch(r"[a-z0-9]+(?:[.-][a-z0-9]+)*", name) for name in names)):
            raise ValueError("invalid resource discovery")
    except ValueError:
        raise RetryableFailed("the Kubernetes resource types could not be discovered") from None
    return set(names)


def cluster_inventory(kubectl, namespace):
    scope = ["-n", namespace]
    items = cluster(kubectl, [*scope, "get", KINDS])
    available = None
    for kind, where in [(k, scope) for k in OPTIONAL_KINDS] + [(k, []) for k in CLUSTER_KINDS]:
        if available is not None and kind not in available:
            continue
        try:
            items.extend(cluster(kubectl, [*where, "get", kind], allow_empty=True))
        except KubernetesQueryFailed:
            # A failed GET is harmless only when fresh discovery confirms
            # that this optional type is absent. Present-kind errors fail.
            if available is None:
                available = available_resources(kubectl)
            if kind in available:
                raise
    distinct = {}
    for item in items:
        identity = (item["kind"], item["metadata"]["name"])
        if identity in distinct and distinct[identity] != item:
            raise RetryableFailed("the Kubernetes object inventory was inconsistent")
        distinct[identity] = item
    return [distinct[key] for key in sorted(distinct)]


def binary_data_problem(item, known):
    """Inspect ConfigMap bytes as text without changing the exported representation."""
    if item["kind"] != "ConfigMap" or "binaryData" not in item:
        return None
    data = item["binaryData"]
    if not isinstance(data, dict):
        return "unreadable binary data"
    for name, encoded in data.items():
        try:
            text = base64.b64decode(encoded, validate=True).decode("utf-8")
        except (TypeError, ValueError):
            return "unreadable binary data"
        if "\x00" in text:
            return "unreadable binary data"
        problem = embedded_json_problem(text, known, name) or looks_secret(text, known)
        if problem:
            return problem
    return None


def configmap_data_problem(item, known):
    if item["kind"] != "ConfigMap" or "data" not in item:
        return None
    data = item["data"]
    if not isinstance(data, dict) or any(not isinstance(value, str) for value in data.values()):
        return "unreadable ConfigMap data"
    for name, text in data.items():
        problem = embedded_json_problem(text, known, name)
        if problem:
            return problem
    return None


def kubernetes_embedded_json_problem(item, known):
    # All resource kinds may carry encoded JSON, for example in an env value,
    # command argument or annotation. Plain strings are ignored by the bounded
    # JSON scanner; the original resource still goes through looks_secret.
    try:
        for text in json_text_values(item):
            problem = embedded_json_problem(text, known)
            if problem:
                return problem
    except RecursionError:
        return "unreadable structured data"
    return None


# Only the following setup fields have a recovery contract. The secret checks
# above are an additional veto, never authority to copy an unknown field.
def matches(pattern):
    return lambda value: isinstance(value, str) and re.fullmatch(pattern, value) is not None


instance_id = matches("instance_[0-9a-f]{32}")
identifier = matches(r"[A-Za-z0-9][A-Za-z0-9_.-]{0,252}")
local_path = matches(r"/(?:[a-zA-Z0-9_.@-]+/)*[a-zA-Z0-9_.@-]+")
duration = matches(r"[0-9]+(?:ms|s|m|h|d)?")
number = lambda value: type(value) is int and 0 <= value < 2**63
boolean = lambda value: type(value) is bool
reference = {"name": identifier, "key": identifier, "optional": boolean}
container_fields = {
    "name": identifier, "image": matches(r"[a-zA-Z0-9][a-zA-Z0-9_./:-]*(?:@sha256:[0-9a-f]{64})?"),
    "imagePullPolicy": matches("Always|Never|IfNotPresent"),
    "ports": [{"name": identifier, "containerPort": number, "protocol": matches("UDP|TCP|SCTP")}],
    "volumeMounts": [{"name": identifier, "mountPath": local_path, "readOnly": boolean}],
    "env": [{"name": identifier, "valueFrom": {"secretKeyRef": reference, "configMapKeyRef": reference}}],
    "securityContext": {"readOnlyRootFilesystem": boolean, "runAsNonRoot": boolean,
                        "runAsUser": number, "runAsGroup": number, "allowPrivilegeEscalation": boolean},
}
pod_fields = {
    "containers": [container_fields], "initContainers": [container_fields],
    "serviceAccountName": identifier, "automountServiceAccountToken": boolean,
    "volumes": [{"name": identifier, "persistentVolumeClaim": {"claimName": identifier},
                 "secret": {"secretName": identifier}, "configMap": {"name": identifier}}],
}
labels = {key: identifier for key in ("app", "app.kubernetes.io/name", "app.kubernetes.io/component")}
metadata = {"name": identifier, "namespace": identifier, "labels": labels}
spec_fields = {
    "Deployment": {"replicas": number, "selector": {"matchLabels": labels},
                   "template": {"metadata": metadata, "spec": pod_fields}},
    "Service": {"type": matches("ClusterIP|NodePort|LoadBalancer"), "selector": labels,
                "ports": [{"name": identifier, "port": number, "targetPort": lambda v: number(v) or identifier(v),
                           "protocol": matches("TCP|UDP|SCTP")}]},
    "PersistentVolumeClaim": {"storageClassName": identifier, "accessModes": [matches("ReadWriteOnce|ReadOnlyMany|ReadWriteMany|ReadWriteOncePod")],
                              "resources": {"requests": {"storage": matches(r"[0-9]+[KMGT]i?")}}},
    "Ingress": {"ingressClassName": identifier, "tls": [{"secretName": identifier, "hosts": [identifier]}]},
    "IngressRoute": {"entryPoints": [identifier], "tls": {"secretName": identifier}},
    "Certificate": {"secretName": identifier, "issuerRef": {"name": identifier, "kind": identifier}, "dnsNames": [identifier]},
    "NetworkPolicy": {"policyTypes": [matches("Ingress|Egress")], "podSelector": {"matchLabels": labels}},
    "ClusterIssuer": {}, "ConfigMap": {}, "Middleware": {},
}
host_fields = {
    "version": number, "source_root": local_path, "instance_id": instance_id,
    "state_dir": local_path, "rclone_binary": local_path, "rclone_config": local_path,
    "remote": matches("[a-zA-Z0-9_-]+:[a-zA-Z0-9/_-]+"), "keep": number, "timeout": duration,
    "max_bundle_bytes": number, "min_free_bytes": number, "configs": [local_path], "phase_lease": local_path,
    "max_age_seconds": number, "reports": [{"config": local_path, "file": local_path, "label": identifier}],
}
catalog_fields = {"version": number, "capabilities": [{
    "id": identifier, "account": identifier, "organization": identifier, "channels": [matches("cli|hosted")],
    "named_ci_watch_reader_account_id": number, "github_credential_file": local_path,
    "git_executable": local_path, "cli_executable": local_path,
    "authentication_environment": {key: local_path for key in (
        "HOME", "APPDATA", "USERPROFILE", "LOCALAPPDATA", "XDG_CONFIG_HOME", "XDG_DATA_HOME", "XDG_CACHE_HOME")},
}]}
unit_fields = {
    "Service": {"Type": matches("simple|oneshot|exec|notify"), "User": identifier, "Group": identifier,
                "UMask": matches("[0-7]{3,4}"), "TimeoutStartSec": duration, "TimeoutStopSec": duration,
                "WorkingDirectory": local_path, "ProtectSystem": matches("strict|full|yes|no"),
                "NoNewPrivileges": matches("yes|no"), "PrivateTmp": matches("yes|no"),
                "ProtectHome": matches("yes|no|read-only|tmpfs"), "Restart": matches("always|no|on-failure"),
                "ExecStart": matches(r"/[a-zA-Z0-9_./-]+(?: backup-push-batch)?(?: --(?:config|token-file|github-token-file|credential-file|passphrase-file) /[a-zA-Z0-9_./-]+)*")},
    "Timer": {"OnBootSec": duration, "OnUnitActiveSec": duration, "Persistent": matches("yes|no")},
    "Unit": {"After": identifier, "Wants": identifier},
    "Install": {"WantedBy": identifier},
}


class SetupOmissions:
    """Limit the expanded location list across all files and resources."""

    def __init__(self):
        self.records = []
        self.remaining = MAX_OMISSION_BYTES

    def append(self, location):
        size = len(location.encode("utf-8")) + 1  # include the newline in OMITTED.txt
        if len(self.records) >= MAX_OMISSIONS or size > self.remaining:
            raise Failed("setup omissions exceed the supported limit")
        self.remaining -= size
        self.records.append(location)


def project_fields(value, rule, path, omitted):
    if isinstance(rule, dict) and isinstance(value, dict):
        result = {}
        for index, (key, child) in enumerate(value.items(), 1):
            if key not in rule:
                # Keys of maps (and arbitrary JSON keys) may themselves hold secrets.
                if key in {"binaryData", "data", "annotations", "args", "value", "command", "env"}:
                    omitted.append(f"{path}.{key}")
                else:
                    omitted.append(f"{path} field #{index}")
                continue
            safe = project_fields(child, rule[key], f"{path}.{key}", omitted)
            if safe is not None:
                result[key] = safe
        return result
    if isinstance(rule, list) and isinstance(value, list):
        return [part for i, item in enumerate(value)
                if (part := project_fields(item, rule[0], f"{path}[{i}]", omitted)) is not None]
    if callable(rule) and rule(value):
        return value
    omitted.append(path)
    return None


def project_unit(text, path, omitted):
    result, section, continued = [], None, False
    for index, line in enumerate(text.splitlines(), 1):
        # Comments neither start nor end a continued directive.
        if line.lstrip().startswith(("#", ";")):
            continue
        tail = line.endswith(chr(92))
        if not continued and not tail:
            if line.startswith("[") and line.endswith("]"):
                section = unit_fields.get(line[1:-1])
                if section is not None:
                    result.append(line)
                    continue
            key, separator, value = line.partition("=")
            # Empty assignments reset systemd lists (notably ExecStart in
            # drop-ins). Preserve the reset, never an unrecognized directive.
            if separator and section and key in section and (not value.strip() or section[key](value)):
                result.append(line)
                continue
        continued = tail
        if line.strip():
            omitted.append(f"{path} line {index}")
    return "".join(line + "\n" for line in result)


def local_setup_rule(name):
    if name == "files/var/lib/firecontroller/operator-hosted-v1/catalog.json":
        return catalog_fields
    if name == "files/var/lib/firecontroller/operator-hosted-v1/merge-gate.json":
        return {"version": number, "app_id": number, "installation_id": number, "private_key_file": local_path}
    if (re.fullmatch(r"files/etc/firecontroller/(?:offsite(?:-[a-zA-Z0-9_-]+)?|batch)\.json", name)
            or re.fullmatch(r"files/var/lib/firecontroller/operator-offsite-v1/[a-zA-Z0-9_-]+/offsite\.json", name)):
        return host_fields
    return None


def supported_setup(name, text, omitted, known):
    if name.startswith("files/etc/systemd/"):
        return project_unit(text, name, omitted)
    try:
        data = json.loads(text, object_pairs_hook=unique_json_object)
    except RecursionError:
        raise Failed("setup JSON exceeds the supported nesting") from None
    if name.startswith("kubernetes/"):
        kind = data["kind"]
        if kind not in spec_fields:
            omitted.append("unsupported Kubernetes resource")
            return None
        spec = spec_fields[kind]
        if kind == "Middleware" and middleware_named_view(data) is not None:
            spec = {key: {"secret": identifier} for key in ("basicAuth", "digestAuth")}
        rule = {"apiVersion": matches(r"[a-zA-Z0-9.-]+(?:/[a-zA-Z0-9.-]+)?"), "kind": identifier,
                "metadata": metadata, "spec": spec}
    elif (rule := local_setup_rule(name)) is None:
        # These names are operator-controlled and can themselves contain
        # private text or control characters. Identify ordinary paths only.
        candidate = re.fullmatch(r"files/etc/firecontroller/([A-Za-z0-9][A-Za-z0-9_.-]{0,252})\.json", name)
        if candidate and not (looks_secret(name, known) or looks_secret(candidate[1], known)):
            omitted.append("unsupported local setup file: " + name)
        else:
            omitted.append("unsupported local setup file (name withheld)")
        return None
    safe = project_fields(data, rule, name, omitted)
    if safe is not None:
        return json.dumps(safe, indent=1, sort_keys=True) + "\n"
    return None


def hosted_settings(root, items):
    """A missing file is optional only with explicit evidence from the controller's arguments."""
    deployments = [item for item in items if item["kind"] == "Deployment" and item["metadata"]["name"] == "firecontroller"]
    args = None
    if len(deployments) == 1:
        try:
            containers = deployments[0]["spec"]["template"]["spec"]["containers"]
            controller, = [c for c in containers if c["name"] == "controller"]
            values = controller["args"]
            if (isinstance(values, list) and values and all(isinstance(v, str) and "$(" not in v for v in values)
                    and not controller.get("command")):
                args = {v.split("=", 1)[0].lstrip("-") for v in values if v.startswith("-")}
        except (KeyError, TypeError, ValueError):
            pass  # An unknown deployment keeps the required-file check.
    for flag, filename in (("review-catalog", "catalog.json"), ("merge-gate-config", "merge-gate.json")):
        name = "var/lib/firecontroller/operator-hosted-v1/" + filename
        try:
            (root / name).lstat()
        except FileNotFoundError:
            if args is not None and flag not in args:
                continue
            raise Failed("no set-up file matches " + name) from None
        yield name


def setup_files(root, kubectl, namespace, *, paths=()):
    """The set-up files as one archive, the same bytes while they are the same, and what was left out."""
    files, left_out, known = {}, [], secrets(root, paths)
    named_views, omitted, labels = {}, SetupOmissions(), {}
    if not known:
        raise Failed("this server's own secrets could not be read, so nothing can be checked against them")

    remaining = MAX_SETUP_BYTES

    def retain(name, text):
        nonlocal remaining
        remaining -= len(text.encode("utf-8"))
        if remaining < 0:
            raise Failed("combined setup input exceeds the supported size")
        files[name] = text

    def screened(label, reason):
        left_out.append(f"{label} {reason}")
        omitted.append(label + " (screened out)")

    items = cluster_inventory(kubectl, namespace)
    for index, item in enumerate(items, 1):
        if item["kind"] not in spec_fields or not identifier(item["metadata"]["name"]):
            omitted.append(f"Kubernetes resource #{index}")
            continue
        name = "kubernetes/%s-%s.json" % (item["kind"].lower(), item["metadata"]["name"])
        labels[name] = f"Kubernetes resource #{index} ({item['kind']})"
        if looks_secret(item["metadata"]["name"], known) or looks_secret(name, known):
            screened(labels[name], "has a private or unsafe filename")
            continue
        problem = (binary_data_problem(item, known) or configmap_data_problem(item, known)
                   or kubernetes_embedded_json_problem(item, known))
        if problem:
            screened(labels[name], "holds " + problem)
            continue
        retain(name, json.dumps(item, indent=1, sort_keys=True) + "\n")
        named_views[name] = middleware_named_view(item)
    local_index = 0

    def add_local(path):
        nonlocal local_index
        local_index += 1
        relative = path.relative_to(root)
        name = "files/" + str(relative)
        # A selected filename can itself contain a credential. Screen it
        # before it can enter an archive name, projection path or diagnostic.
        if (not re.fullmatch(r"files/(?:[a-zA-Z0-9_.@-]+/)*[a-zA-Z0-9_.@-]+", name)
                or looks_secret(name, known)
                or any(looks_secret(part, known) for part in relative.parts)):
            if name.startswith("files/etc/systemd/") or local_setup_rule(name) is not None:
                label = f"Local setup file #{local_index}"
                left_out.append(label + " has a private or unsafe filename")
                omitted.append(label + " (name withheld)")
            else:
                omitted.append(f"unsupported local setup file (name withheld) #{local_index}")
            return
        retain(name, read_local(path))

    for relative in hosted_settings(root, items):
        add_local(root / relative)
    for pattern in (*SETUP_FILES, LEGACY_DESTINATIONS):
        found = sorted(matching_files(root, pattern))
        if not found and pattern not in (SYSTEMD_DROP_INS, LEGACY_DESTINATIONS):
            raise Failed("no set-up file matches " + pattern)
        for path in found:
            add_local(path)
    for name, text in sorted(files.items()):
        if name.startswith("files/") and name.lower().endswith(".json"):
            # These are explicit JSON setup files, just like JSON stored
            # inside a ConfigMap. Keep the same bounds and fail-closed scan.
            what = embedded_json_problem(text, known, name)
        else:
            what = looks_secret(text, known, named_views.get(name))
        if what:
            screened(labels.get(name, name), "holds what looks like " + what)
            del files[name]
            continue
        projected = supported_setup(name, text, omitted, known)
        if projected is None:
            del files[name]
        else:
            files[name] = projected
    if omitted.records:
        files["OMITTED.txt"] = ("Partial recovery settings. Recreate omitted settings before use. "
                                "Field numbers start at one in the source JSON or in sorted key order for Kubernetes.\n" +
                                "\n".join(sorted(omitted.records)) + "\n")
        print(f"Recovery archive skipped {len(omitted.records)} items. See OMITTED.txt.", file=sys.stderr)
    out = io.BytesIO()
    with zipfile.ZipFile(out, "w", zipfile.ZIP_DEFLATED) as archive:
        for name in sorted(files):
            archive.writestr(zipfile.ZipInfo(name, (2000, 1, 1, 0, 0, 0)), files[name], zipfile.ZIP_DEFLATED)
    if out.tell() > MAX_OUTPUT_BYTES:
        raise Failed("generated setup archive exceeds the supported size")
    return out.getvalue(), left_out


def recovery_fetch(config):
    if not instance_id(config.get("instance_id")):
        raise Failed("invalid recovery instance ID")
    # Preserve the actual transfer/recovery bound. Older minimal key-helper
    # metadata did not carry this field; keep its previous default only then.
    limit = config.get("max_bundle_bytes", 16 << 30)
    if type(limit) is not int or not 1024 <= limit <= 1 << 40:
        raise Failed("invalid recovery size limit")
    return {"version": 1, "source_root": "/PRIVATE/none", "instance_id": config["instance_id"], "state_dir": "/PRIVATE/state",
            "rclone_binary": "/PRIVATE/rclone", "rclone_config": "/PRIVATE/rclone.conf", "remote": config["remote"],
            "keep": 1, "timeout": "60m", "max_bundle_bytes": limit}


def fetch_block(value):
    """Keep each copyable configuration within backup-fetch's file limit."""
    shared = isinstance(value, list)
    records = value if shared else [value]
    # Include the note indentation, the extra array indentation and a final newline.
    padding = "  " if shared else ""
    if all(len(textwrap.indent(indent(json.dumps(row, indent=2)), padding).encode()) <= MAX_FETCH_BYTES
           for row in records):
        return indent(json.dumps(value, indent=2))
    # At the boundary, put one complete object on each line without padding.
    lines = [json.dumps(row, separators=(",", ":")) for row in records]
    if any(len(line.encode()) + 1 > MAX_FETCH_BYTES for line in lines):
        raise Failed("recovery configuration exceeds the fetch size limit")
    return "[\n" + ",\n".join(lines) + "\n]\n" if shared else lines[0] + "\n"


def documents(config, settings):
    """The folder the backups are in, the key file and the note, for one destination."""
    # Preserve the alias paths on either side of crypt so the original
    # fetch configuration works with the restored rclone settings.
    remote, base, seen, sections_to_keep = config["remote"], None, set(), []
    while True:
        cloud, separator, _ = remote.partition(":")
        if not separator or not cloud or cloud in seen or cloud not in settings:
            raise Failed("unresolved or cyclic recovery remote")
        seen.add(cloud)
        section = settings[cloud]
        kind = section.get("type")
        if kind in ("drive", "onedrive", "dropbox", "mega", "s3"):
            break
        remote = section.get("remote", "")
        if kind == "alias":
            sections_to_keep.append(section_text(cloud, {"type": kind, "remote": remote}))
        elif kind == "crypt" and base is None:
            base = remote
            sections_to_keep.append(section_text(cloud, {k: v for k, v in section.items() if k in CRYPT_OPTIONS}))
        else:
            raise Failed("unsupported recovery remote chain")
    if base is None:
        return None
    key = "# Opens the FireController backups beside this folder. HOW-TO-RESTORE.txt says how.\n" + "\n".join(sections_to_keep)
    public = PUBLIC + ("root_namespace",) if kind == "dropbox" else PUBLIC
    where = section_text(cloud, {k: v for k, v in settings[cloud].items() if k in public})
    fetch = fetch_block(recovery_fetch(config))
    note = f"""How to restore FireController from these backups
===============================================

The folder beside this one, with the scrambled name, holds FireController's backups,
encrypted. {KEY}, next to this note, opens them. Anyone who can read both can
read the backups, so keep them private.

You need: this cloud account, the FireController repository, and a Linux machine.
/PRIVATE below is any new folder that only you can read (chmod 700).

1. Get the programs as docs/rebuild-lost-server.md in the repository says (step 2).

2. Sign in to this cloud account. Run
       /PRIVATE/rclone config --config /PRIVATE/rclone.conf
   and make a connection with this name and these settings:

{indent(where)}
3. Add the key: put the contents of {KEY} at the end of /PRIVATE/rclone.conf,
   then run chmod 600 /PRIVATE/rclone.conf

4. Save this as /PRIVATE/offsite.json:

{fetch}
   Then fetch the newest backup and restore it (make the configuration private first):
       chmod 600 /PRIVATE/offsite.json
       fcd backup-fetch --config /PRIVATE/offsite.json --destination /PRIVATE/fetched
       fcd restore --bundle /PRIVATE/fetched/BACKUP_ID --data-dir /PRIVATE/data --timeout 45m

5. Go on with step 4 of docs/rebuild-lost-server.md. For its step 6, {SETUP} beside
   this note holds partial settings for the server. Read OMITTED.txt if present.
   Recreate missing settings, including commands, environment values, ConfigMaps
   and proxy rules, before installing files or applying Kubernetes objects.

6. Make these again. They are not stored here on purpose, and no records are lost without them.

   GitHub token (github.token)            GitHub, Settings, Developer settings, Personal access tokens
   GitHub App key (merge-gate.pem)        GitHub, the App's settings page, Private keys
   GitHub webhook secret                  any new random value, set both in the webhook or App settings
     (github-webhook.secret)              on GitHub and on the server
   CodeRabbit logins (auth.json, three)   sign each account in again with the CodeRabbit command line tool
   Cloud logins (rclone.conf)             OneDrive and Google: sign in with rclone config; Google also needs
                                          its OAuth client from Google Cloud. S3: a new access key in AWS IAM
   Phone alert address (health-push.url)  a new private ntfy topic, then subscribe to it on the phone
   Outside monitor address                the site-down check's ping address, on the monitor's site
     (health-alive.url)
   FireController logins                  the admin token is made in step 4 of the guide; then a new login for
                                          each person, worker and connected app
   HTTPS certificate                      issued again by itself once the web address points at the new server

If a backup does not open, the key was changed after it was made. Earlier keys are
here too, as backup-key-until-DATE.conf or backup-key-until-DATE-ID.conf. The ID
only distinguishes files. Use a retained key for backups from before its date; if
several keys have the same date, try the different retained keys.
"""
    return base, key, note


def indent(text):
    return "".join("       " + line + "\n" for line in text.splitlines())


def valid_note_selector(remote):
    return (isinstance(remote, str) and len(remote) <= MAX_FETCH_BYTES
            and re.fullmatch(r"[A-Za-z0-9][A-Za-z0-9_-]*:[A-Za-z0-9][A-Za-z0-9/_-]*", remote)
            and "//" not in remote and not remote.endswith("/"))


def shared_note(previous, note, config, settings, base, key):
    """Keep generated selector records, never previous remote prose or commands."""
    current = recovery_fetch(config)
    invalid = "existing recovery note selectors could not be validated; previous note retained"
    if len(note.encode()) > MAX_NOTE_BYTES:
        raise Failed("generated recovery note exceeds the size limit")
    if not valid_note_selector(current["remote"]):
        raise Failed("invalid recovery selector")
    if previous is None or previous == note.encode():
        return note
    try:
        if len(previous) > MAX_NOTE_BYTES:
            raise ValueError()
        old = previous.decode("utf-8")
        if not old.startswith("How to restore FireController from these backups\n"):
            raise ValueError()
        headings = [marker for marker in (NOTE_SINGLE_FETCH, NOTE_SHARED_FETCH) if marker in old]
        if len(headings) != 1 or old.count(headings[0]) != 1:
            raise ValueError()
        heading = headings[0]
        # The previous writer used a shorter line after the single JSON
        # object. Accept only that exact alternative, never ambiguous notes.
        if old.count(NOTE_FETCH_END) + old.count(PRIOR_SINGLE_FETCH_END) != 1:
            raise ValueError()
        end_marker = NOTE_FETCH_END
        if PRIOR_SINGLE_FETCH_END in old:
            if heading != NOTE_SINGLE_FETCH:
                raise ValueError()
            end_marker = PRIOR_SINGLE_FETCH_END
        body, separator, _ = old.split(heading, 1)[1].partition(end_marker)
        if not separator:
            raise ValueError()
        parsed = json.loads(body, object_pairs_hook=unique_json_object)
        records = parsed if heading == NOTE_SHARED_FETCH else [parsed]
        if not isinstance(records, list) or not 1 <= len(records) <= MAX_NOTE_SELECTORS:
            raise ValueError()
        if heading == NOTE_SHARED_FETCH and len(records) < 2:
            raise ValueError()
        # Accept the previous pretty layout as well as the exact current
        # one. Regenerate both from the validated records below.
        if body != indent(json.dumps(parsed, indent=2)) + "\n" and body != fetch_block(parsed) + "\n":
            raise ValueError()
        retained = {}
        for record in records:
            if not isinstance(record, dict) or record.get("instance_id") != config["instance_id"]:
                raise ValueError()
            remote = record.get("remote")
            if not valid_note_selector(remote) or remote in retained:
                raise ValueError()
            canonical = recovery_fetch(record)
            if record.keys() != canonical.keys() or any(
                    type(record[name]) is not type(value) or record[name] != value
                    for name, value in canonical.items()):
                raise ValueError()
            # Resolve a retained selector exclusively using the current local
            # configuration. Do not let a remote note introduce a different
            # cloud folder or a key/alias chain this note cannot restore.
            derived = documents(record, settings)
            if derived is None or derived[0] != base or derived[1] != key:
                raise ValueError()
            retained[remote] = canonical
        retained[current["remote"]] = current
        if len(retained) == 1:
            return note
        if len(retained) > MAX_NOTE_SELECTORS:
            raise ValueError()
        choices = [retained[remote] for remote in sorted(retained)]
        prefix, separator, suffix = note.partition(NOTE_SINGLE_FETCH)
        _, end, after = suffix.partition(NOTE_FETCH_END)
        if not separator or not end:
            raise ValueError()
        combined = prefix + NOTE_SHARED_FETCH + fetch_block(choices) + "\n" + end + after
        if len(combined.encode()) > MAX_NOTE_BYTES:
            raise ValueError()
        return combined
    except (Failed, ValueError, KeyError, TypeError, RecursionError, configparser.Error):
        raise Failed(invalid) from None


class Folder:
    """The cloud folder, reached with a private copy of the login so the server's own file is never written."""

    def __init__(self, binary, conf, base, work, lock_fd=None):
        self.binary, self.conf, self.work = binary, conf, work
        self.lock_fd = lock_fd
        self.base = (base if base.endswith(":") else base.rstrip("/") + "/") + FOLDER + "/"

    @staticmethod
    def key_document(name):
        return name == KEY or (name.startswith("backup-key-until-") and name.endswith(".conf"))

    def run(self, *args):
        # An in-flight copy must retain the writer lock even if the helper is
        # hard-killed. Closing the parent's descriptor alone must not free it.
        command = [self.binary, "--config", str(self.conf), *args]
        pass_fds = () if self.lock_fd is None else (self.lock_fd,)
        limit, description = MAX_OUTPUT_BYTES, "rclone response"
        if args[0] == "cat":
            name = args[1].removeprefix(self.base)
            if self.key_document(name):
                limit, description = MAX_KEY_BYTES, "remote recovery key"
            elif name == NOTE:
                limit, description = MAX_NOTE_BYTES, "remote recovery note"
        # Match the transfer process in internal/offsite/rclone.go. Inherited
        # provider options must not redirect both the copy and its read-back.
        allowed = ("PATH", "SystemRoot", "HTTP_PROXY", "HTTPS_PROXY", "NO_PROXY",
                   "http_proxy", "https_proxy", "no_proxy", "SSL_CERT_FILE", "SSL_CERT_DIR")
        env = {key: os.environ[key] for key in allowed if key in os.environ}
        env.update(HOME=str(self.work), XDG_CACHE_HOME=str(self.work), TMPDIR=str(self.work),
                   LANG="C.UTF-8", NO_COLOR="1")
        returncode, body = bounded_output(command, limit=limit, timeout=300,
                                          description=description, pass_fds=pass_fds, env=env)
        if returncode == 3 and args[0] == "lsjson":  # the folder is not there yet
            return b"[]"
        if returncode:
            raise RetryableFailed("rclone %s failed (exit %d)" % (args[0], returncode))  # its message can hold private details
        return body

    def names(self):
        raw = self.run("lsjson", self.base, "--files-only", "--max-depth", "1")
        try:
            items = json.loads(raw)
        except RecursionError:
            raise Failed("rclone listing exceeds the supported nesting") from None
        if not isinstance(items, list) or any(not isinstance(item, dict) or not isinstance(item.get("Name"), str)
                                              for item in items):
            raise Failed("rclone listing is invalid")
        return {item["Name"] for item in items}

    def read(self, name):
        # A note has an explicit validation bound. Request one extra byte so a
        # valid-looking truncated prefix cannot be accepted as the entire note.
        if name == NOTE:
            return self.run("cat", self.base + name, "--head", str(MAX_NOTE_BYTES + 1))
        if self.key_document(name):
            return self.run("cat", self.base + name, "--head", str(MAX_KEY_BYTES + 1))
        return self.run("cat", self.base + name)

    def write(self, name, body, *, immutable=False):
        path = self.work / "upload"
        path.write_bytes(body)
        self.run("copyto", str(path), self.base + name, "--immutable" if immutable else "--ignore-times")
        if self.read(name) != body:
            raise RetryableFailed(name + " did not read back as written")


def recovery_chain(settings):
    # Compare the actual stored bindings, independently of password rotations
    # and of which sections are still present in the local configuration.
    return {name: (settings[name].get("type"), settings[name].get("remote"))
            for name in settings.sections()}


def keep(config_path, now, setup=None, *, lock_fd=None):
    config = read_destination(config_path)
    text = read_local(config["rclone_config"])
    settings = sections(text)
    found = documents(config, settings)
    if found is None:
        return "not encrypted, so there is no key to store"
    base, key, note = found
    current = key.encode()
    if len(current) > MAX_KEY_BYTES:
        raise Failed("generated recovery key exceeds the supported size")
    with tempfile.TemporaryDirectory() as work:  # private to this user
        conf = Path(work, "rclone.conf")
        conf.touch(0o600)
        conf.write_text(text)
        folder = Folder(config["rclone_binary"], conf, base, Path(work), lock_fd)
        names, done = folder.names(), []
        previous_note = folder.read(NOTE) if NOTE in names else None
        # Validate retained selectors before changing the shared recovery key
        # or note. The invocation lock also covers manual --only and retries.
        note = shared_note(previous_note, note, config, settings, base, key)
        old = folder.read(KEY) if KEY in names else None
        if old != current:
            preserve = False
            if old is not None:
                try:
                    prior = sections(old.decode())
                except (ValueError, configparser.Error):
                    # Retain the exact damaged bytes before replacing them.
                    preserve = True
                else:
                    updated = sections(key)
                    # Empty and comment-only files parse as INI but have no
                    # binding. Preserve them like other damaged keys.
                    if prior.sections() and recovery_chain(prior) != recovery_chain(updated):
                        raise Failed("recovery remote chain changed; previous key retained")
                    preserve = prior != updated
            if preserve:
                # Keep names distinct even for same-second rotations or retries;
                # the suffix is random, not derived from any key material.
                earlier = "backup-key-until-%s-%s.conf" % (now.strftime("%Y%m%d-%H%M%S"), uuid.uuid4().hex)
                folder.write(earlier, old, immutable=True)  # never replace an earlier key
                done.append("the earlier key kept as " + earlier)
            folder.write(KEY, current)
            done.append("key written")
        for name, body, what in ((NOTE, note.encode(), "note"), (SETUP, setup, "set-up files")):
            if body is not None and (name not in names or (previous_note if name == NOTE else folder.read(name)) != body):
                folder.write(name, body)
                done.append(what + " written")
    return "; ".join(done) or "up to date"


def report(root, failed, now):
    """Say how this run went, and since when it has been failing. Only public labels go here. Details stay in the journal."""
    path, stamp = root / RESULT, now.strftime("%Y-%m-%dT%H:%M:%SZ")
    result = {"version": 1, "observed_at": stamp}
    if failed:
        try:
            since = read_local_json(path).get("failing_since")
        except (OSError, ValueError, AttributeError, Failed):
            since = None
        if not isinstance(since, str):
            since = None
        result.update(failing_since=since or stamp, problem=re.sub("[^a-z0-9 ,_-]", "-", ", ".join(failed).lower())[:100])
    owner = path.parent.stat()
    with tempfile.NamedTemporaryFile("w", dir=path.parent, prefix=".backup-key-", delete=False) as out:  # private to its owner
        try:
            out.write(json.dumps(result) + "\n")
            out.flush()
            os.fsync(out.fileno())
            os.fchown(out.fileno(), owner.st_uid, owner.st_gid)
            os.replace(out.name, path)
        except BaseException:
            Path(out.name).unlink(missing_ok=True)
            raise


def attempt(paths, setup_from, tries=1, pause=300, *, lock_fd=None):
    """Bring each destination up to date; retry only potentially transient failures."""
    failed, terminal, setup = {}, set(), None
    setup_pending = bool(setup_from)
    # Index the original selection once. Filenames can be private, and retries
    # of a subset must keep the same numbers in the journal and health report.
    positions = range(len(paths))
    pending = positions
    setup_blocked = None
    for left in reversed(range(max(1, tries))):
        if setup_pending:
            setup_pending = False
            try:
                setup, left_out = setup_files(*setup_from, paths=paths)
                if left_out:
                    failed[None] = "set-up files"
                else:
                    failed.pop(None, None)
                for line in left_out:
                    print("LEFT OUT: " + line, file=sys.stderr, flush=True)
                # A recovered setup archive must also reach destinations whose keys/notes
                # succeeded on an earlier attempt. Never retry a deterministic local failure.
                pending = [i for i in positions if i not in terminal]
            except SelectedDestinationUnavailable as error:
                # The per-destination check below already reports this exact
                # unreadable configuration. Never publish an unscreened archive.
                setup_blocked = paths.index(error.path)
                setup = None
            except (Failed, OSError, KeyError, ValueError, configparser.Error, subprocess.SubprocessError) as error:
                failed[None] = "set-up files"  # keys/notes still go; last good setup stays
                setup_pending = isinstance(error, (RetryableFailed, subprocess.SubprocessError))
                print("set-up files: FAILED: %s" % (error if isinstance(error, Failed) else type(error).__name__), file=sys.stderr, flush=True)
        retry = []
        for i in pending:
            name = f"destination-{i + 1}"
            try:
                print("%s: %s" % (name, keep(paths[i], datetime.datetime.now(datetime.timezone.utc), setup, lock_fd=lock_fd)), flush=True)
                failed.pop(i, None)
            except (Failed, OSError, KeyError, ValueError, configparser.Error, subprocess.SubprocessError) as error:
                failed[i] = name
                if isinstance(error, (RetryableFailed, subprocess.SubprocessError)):
                    retry.append(i)
                else:
                    terminal.add(i)
                print("%s: FAILED: %s" % (name, error if isinstance(error, Failed) else type(error).__name__), file=sys.stderr, flush=True)
        pending = retry
        if not setup_pending and not pending:
            break
        if left:
            time.sleep(pause)
    if setup_blocked is not None and setup_blocked not in failed:
        # A concurrent local correction may let the destination check succeed,
        # but this run did not create a screened setup archive.
        failed[None] = "set-up files"
        print("set-up files: FAILED: selected destination settings could not be read",
              file=sys.stderr, flush=True)
    return [failed[i] for i in (None, *positions) if i in failed]


def main(argv=None):
    parser = argparse.ArgumentParser(description=__doc__.splitlines()[0])
    parser.add_argument("--batch", type=Path, default="/etc/firecontroller/offsite-batch.json", help="the offsite batch settings, which list each destination")
    parser.add_argument("--only", type=Path, help="one destination's offsite.json instead")
    parser.add_argument("--root", type=Path, default="/", help="the folder that holds the server's etc and var")
    parser.add_argument("--kubectl", default="/usr/local/bin/k3s kubectl")
    parser.add_argument("--namespace", default="firecontroller")
    parser.add_argument("--tries", type=int, default=1, help="how often to try transient failures before failing")
    parser.add_argument("--pause", type=float, default=300, help="seconds between tries")
    args = parser.parse_args(argv)
    # Both entry points use the installed host's existing health directory.
    # A stable directory inode is shared even with the service's PrivateTmp;
    # the atomically replaced result file would not be a stable lock object.
    try:
        lock_fd = os.open(args.root / Path(RESULT).parent, os.O_RDONLY | os.O_DIRECTORY | os.O_NOFOLLOW)
    except OSError:
        print("FAILED: recovery writer lock directory is unavailable", file=sys.stderr, flush=True)
        return 1
    try:
        try:
            fcntl.flock(lock_fd, fcntl.LOCK_EX)
        except OSError:
            print("FAILED: recovery writer lock could not be acquired", file=sys.stderr, flush=True)
            return 1
        # Do not take local configuration snapshots before owning the lock.
        # A waiting or failed acquisition must not overwrite the owner's result.
        return run_locked(args, lock_fd)
    finally:
        # No LOCK_UN: a surviving rclone child can still hold this description.
        os.close(lock_fd)


def run_locked(args, lock_fd):
    try:
        try:
            paths = [args.only] if args.only else read_local_json(args.batch)["configs"]
            if not args.only and (not isinstance(paths, list) or not paths or
                                  any(not isinstance(path, str) or not path.strip() or "\x00" in path for path in paths)):
                raise ValueError("invalid batch settings")
        except (OSError, ValueError, KeyError, TypeError, Failed):
            # Do not expose malformed configuration or leave an old success.
            print("batch settings: FAILED: configuration could not be read", file=sys.stderr, flush=True)
            failed = ["batch settings"]
        else:
            failed = attempt(paths, (args.root, args.kubectl.split(), args.namespace), args.tries, args.pause, lock_fd=lock_fd)
        if not args.only:
            report(args.root, failed, datetime.datetime.now(datetime.timezone.utc))
    except InterruptedRun:
        # The signal has already unwound keep() and its private temporary
        # files. Do not leave an earlier successful batch result in place.
        if not args.only:
            try:
                report(args.root, ["interrupted"], datetime.datetime.now(datetime.timezone.utc))
            except OSError:
                print("FAILED: interrupted run result could not be written", file=sys.stderr, flush=True)
        raise
    return 1 if failed else 0


STOP_SIGNALS = (signal.SIGTERM, signal.SIGHUP, signal.SIGINT)


def terminate(signum, _frame):
    # timeout/systemd or the terminal may signal both the process and its
    # group. Neither a repeated nor a different signal may interrupt cleanup.
    signal.signal(signum, signal.SIG_IGN)
    for other in STOP_SIGNALS:
        if other != signum:
            signal.signal(other, signal.SIG_IGN)
    raise InterruptedRun(128 + signum)


def main_with_signals(argv=None):
    previous = {sig: signal.getsignal(sig) for sig in STOP_SIGNALS}
    try:
        signal.signal(signal.SIGTERM, terminate)
        # Preserve inherited ignores for background and nohup runs.
        for sig in (signal.SIGHUP, signal.SIGINT):
            if previous[sig] != signal.SIG_IGN:
                signal.signal(sig, terminate)
        return main(argv)
    finally:
        for sig, handler in previous.items():
            signal.signal(sig, handler)


if __name__ == "__main__":
    sys.exit(main_with_signals())
