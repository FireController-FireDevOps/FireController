#!/usr/bin/env python3
"""Start a new release on a private copy of the database, use it, stop it.

deploy_host.py runs this inside a network of its own that holds only loopback,
so the copy cannot reach GitHub, wake an agent or send an alert. It refuses to
run anywhere else. The copy is thrown away afterwards (docs/hosting.md#trial-start).
"""
import argparse
import hashlib
import json
import os
from pathlib import Path
import re
import secrets
import signal
import socket
import sqlite3
import subprocess
import sys
import tempfile
import time
import urllib.error
import urllib.request

LIMIT_SECONDS = 180
READ_SECONDS = 60
# What the website and the agents open first, for every project.
PROJECT_READS = ("", "/workers", "/jobs", "/delivery", "/notes", "/changes", "/roles", "/settings", "/health/issues",
                 "/tracking/items", "/reviews/queue", "/reviews/next", "/reviews/scheduling", "/reviews/deferred")


class TrialError(Exception):
    pass


def require_sealed_network():
    names = [name for _, name in socket.if_nameindex()]
    if names != ["lo"]:
        raise TrialError("the trial needs a network of its own with only loopback; found " + ", ".join(names))
    subprocess.run(["ip", "link", "set", "lo", "up"], check=True)


def add_reader(database):
    """A throwaway administrator that exists only in this copy."""
    token = "fc_admin_" + secrets.token_hex(24)
    connection = sqlite3.connect(database, timeout=30)
    try:
        with connection:
            connection.execute("INSERT INTO credentials(id,principal_id,token_sha256,is_admin,revoked) VALUES(?,?,?,1,0)",
                               ("credential_trial_start", "principal_trial_start", hashlib.sha256(token.encode()).hexdigest()))
    finally:
        connection.close()
    return token


class Reader:
    def __init__(self, address, token):
        self.base, self.token = "http://" + address, token
        self.reads, self.slowest, self.slowest_seconds = 0, "", 0.0
        # A proxy named in the environment must not take part.
        self.opener = urllib.request.build_opener(urllib.request.ProxyHandler({}))

    def get(self, path):
        request = urllib.request.Request(self.base + path, headers={"Authorization": "Bearer " + self.token})
        started = time.monotonic()
        try:
            with self.opener.open(request, timeout=READ_SECONDS) as response:
                body = response.read()
        except urllib.error.HTTPError as error:
            raise TrialError("%s answered %d: %s" % (path, error.code, error.read(300).decode(errors="replace"))) from None
        except OSError as error:
            raise TrialError("%s did not answer: %s" % (path, error)) from None
        seconds = time.monotonic() - started
        self.reads += 1
        if seconds > self.slowest_seconds:
            self.slowest, self.slowest_seconds = path, seconds
        return body


def use(reader, instance):
    reader.get("/readyz")
    page = reader.get("/").decode(errors="replace")
    assets = re.findall(r'(?:src|href)="(/assets/[^"]+)"', page)
    if not assets:
        raise TrialError("the site's front page names no browser files")
    for asset in assets:
        reader.get(asset)
    if json.loads(reader.get("/api/v1/instance"))["instance_id"] != instance:
        raise TrialError("the API answers for another instance")
    projects = json.loads(reader.get("/api/v1/projects"))["items"]
    for project in projects:
        for path in PROJECT_READS:
            reader.get("/api/v1/projects/" + project["id"] + path)
    return len(projects)


def trial(fcd, data, options):
    token = add_reader(data / "firecontroller.sqlite")
    started = time.monotonic()
    with tempfile.TemporaryFile() as errors:
        process = subprocess.Popen([str(fcd), "--data-dir", str(data), "--listen", "127.0.0.1:0", *options],
                                   stdin=subprocess.DEVNULL, stdout=subprocess.PIPE, stderr=errors,
                                   env={"PATH": os.defpath, "HOME": str(data)})
        doing = "starting"
        try:
            line = process.stdout.readline()
            if not line:
                raise TrialError("it exited with %d before it served" % process.wait())
            event = json.loads(line)
            result = {"start_seconds": round(time.monotonic() - started, 2)}
            doing = "answering"
            reader = Reader(event["address"], token)
            result["projects"] = use(reader, event["instance_id"])
            result.update(reads=reader.reads, slowest_read=reader.slowest, slowest_seconds=round(reader.slowest_seconds, 2))
            if process.poll() is not None:
                raise TrialError("it exited with %d while it served" % process.returncode)
            doing = "stopping"
            stopping = time.monotonic()
            process.send_signal(signal.SIGTERM)
            if process.wait() != 0:
                raise TrialError("it exited with %d when asked to stop" % process.returncode)
            result["stop_seconds"] = round(time.monotonic() - stopping, 2)
            return result
        except (TrialError, TimeoutError, ValueError, KeyError) as error:
            errors.seek(0, os.SEEK_END)
            errors.seek(max(0, errors.tell() - 400))
            raise TrialError("while %s: %s. Its last lines: %s" % (doing, error or type(error).__name__,
                                                                 errors.read().decode(errors="replace").strip())) from None
        finally:
            process.kill()
            process.wait()
            process.stdout.close()


def out_of_time(*_):
    raise TimeoutError("not finished after %d s" % LIMIT_SECONDS)


def main():
    p = argparse.ArgumentParser(description=__doc__)
    p.add_argument("--fcd", required=True, type=Path)
    p.add_argument("--data-dir", required=True, type=Path)
    p.add_argument("options", nargs="*", help="service options to try, after --")
    a = p.parse_args()
    signal.signal(signal.SIGALRM, out_of_time)
    signal.alarm(LIMIT_SECONDS)
    try:
        require_sealed_network()
        result = trial(a.fcd, a.data_dir, a.options)
    except (TrialError, TimeoutError, OSError, sqlite3.Error, subprocess.SubprocessError) as error:
        raise SystemExit(str(error))
    print(json.dumps(result))


if __name__ == "__main__":
    main()
