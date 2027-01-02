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
import urllib.parse
import urllib.request

LIMIT_SECONDS = 420
READ_SECONDS = 60
# What the website and the agents open first, for every project.
PROJECT_READS = ("", "/workers", "/jobs", "/delivery", "/notes", "/changes", "/roles", "/settings", "/health/issues",
                 "/reviews/queue", "/reviews/next", "/reviews/scheduling", "/reviews/deferred")
# The pages a browser opens on the copy: these for every project, then the PRs
# at the front of each queue, until the time is used up.
PROJECT_PAGES = ("", "/project", "/reviews", "/jobs", "/workers", "/inbox", "/changes", "/health", "/settings")
PAGE_SECONDS = 120
PULL_PAGES = 15
BROWSER = "firecontroller-trial-browser"
WALK = Path(__file__).resolve().with_name("walk.mjs")  # deploy.py puts it beside this file
CTR = ("k3s", "ctr", "-n", "k8s.io")


class TrialError(Exception):
    pass


def project_segment(project):
    """Encode an opaque project ID as one URL path segment, not a new identity."""
    return urllib.parse.quote(project, safe="")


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

    def sign_in(self, project, instance):
        """Keep the session binding and cookie together for this project."""
        session = secrets.token_hex(16)
        body = json.dumps({"session_id": session, "allow_writes": False, "project_switching": False}).encode()
        request = urllib.request.Request(self.base + "/api/v1/projects/" + project_segment(project) + "/browser-session", data=body, headers={
            "Authorization": "Bearer " + self.token, "X-FC-Instance": instance, "Content-Type": "application/json"})
        try:
            with self.opener.open(request, timeout=READ_SECONDS) as response:
                view = json.load(response)
                if (not isinstance(view, dict) or view.get("session_id") != session
                        or view.get("project_id") != project or view.get("instance_id") != instance
                        or view.get("allow_writes") is not False or view.get("can_edit_presentation") is not False
                        or not view.get("expires_at")):
                    raise TrialError("the browser sign-in returned an unexpected session")
                cookies = response.headers.get_all("Set-Cookie") or []
        except OSError as error:
            raise TrialError("the browser sign-in failed: %s" % error) from None
        for cookie in cookies:
            name, _, value = cookie.partition(";")[0].partition("=")
            if name == "fc-local-browser-" + session and value:
                return {"cookie": {"name": name, "value": value},
                        "binding": {"version": 1, "projectID": project, "instanceID": instance,
                                    "sessionID": session, "expiresAt": view["expires_at"], "selectedworkerID": ""}}
        raise TrialError("the browser sign-in returned no cookie")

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


def active_projects(reader):
    path = "/api/v1/projects"
    seen = set()
    while True:
        page = json.loads(reader.get(path))
        if not isinstance(page.get("items"), list) or not isinstance(page.get("has_more"), bool):
            raise TrialError("invalid project inventory")
        yield from page["items"]
        if not page["has_more"]:
            return
        cursor = page.get("cursor")
        if not page["items"] or not isinstance(cursor, str) or not cursor.strip() or cursor in seen:
            raise TrialError("incomplete project inventory")
        seen.add(cursor)
        path = "/api/v1/projects?" + urllib.parse.urlencode({"cursor": cursor})


def use(reader, instance, binding=None):
    reader.get("/readyz")
    front = reader.get("/")
    if binding:
        # The deploy asks this again of the live site, after the switch.
        from browser_asset_binding import verify_live
        verify_live(binding, binding["source"], front, reader.get)
    page = front.decode(errors="replace")
    assets = re.findall(r'(?:src|href)="(/assets/[^"]+)"', page)
    if not assets:
        raise TrialError("the site's front page names no browser files")
    for asset in assets:
        reader.get(asset)
    if json.loads(reader.get("/api/v1/instance"))["instance_id"] != instance:
        raise TrialError("the API answers for another instance")
    queues = {}
    for project in active_projects(reader):
        for path in PROJECT_READS:
            body = reader.get("/api/v1/projects/" + project_segment(project["id"]) + path)
            if path == "/reviews/queue":
                queues[project["id"]] = [item["number"] for item in json.loads(body).get("items", [])][:PULL_PAGES]
    return queues


def pages_to_open(queues, sessions):
    """Every project's main pages first, then the queues' PRs in turn."""
    home = "/projects/%s"
    paths = [(project, page) for project in queues for page in PROJECT_PAGES]
    paths += [(project, "/reviews/pulls/%d" % pulls[place]) for place in range(PULL_PAGES)
              for project, pulls in queues.items() if place < len(pulls)]
    return [{"path": home % project_segment(project) + page, **sessions[project]} for project, page in paths]


def remove_browser():
    for command in (("task", "rm", "-f", BROWSER), ("container", "rm", BROWSER)):
        subprocess.run([*CTR, *command], capture_output=True, timeout=30)


def open_pages(reader, instance, queues, image, data):
    """Open real pages in the page picture browser. A page that can't read an
    answer or crashes fails the trial; a browser that can't run does not."""
    sessions = {project: reader.sign_in(project, instance) for project in queues}
    request = data / "trial-pages.json"
    request.write_text(json.dumps({"origin": reader.base, "seconds": PAGE_SECONDS, "pages": pages_to_open(queues, sessions)}))
    # The browser runs as another user; the folder above keeps others out.
    request.chmod(0o644)
    script = data / "trial-walk.mjs"
    script.write_bytes(WALK.read_bytes())
    script.chmod(0o644)
    # containerd runs outside this process's own process namespace, so it
    # needs the number the host knows this process by.
    output = ""
    network = "/proc/%s/ns/net" % os.readlink("/proc/self")
    remove_browser()
    try:
        p = subprocess.run([*CTR, "run", "--rm", "--with-ns", "network:" + network, "--memory-limit", str(1 << 30),
                            "--cpus", "1", "--cpu-shares", "10",
                            "--mount", "type=bind,src=%s,dst=/app/tools/pageshot/walk.mjs,options=rbind:ro" % script,
                            "--mount", "type=bind,src=%s,dst=/tmp/pages.json,options=rbind:ro" % request,
                            image, BROWSER, "node", "/app/tools/pageshot/walk.mjs", "/tmp/pages.json"],
                           stdin=subprocess.DEVNULL, capture_output=True, text=True, timeout=PAGE_SECONDS + 60)
        output = p.stdout
        if p.returncode != 0:
            raise ValueError("exit %d: %s" % (p.returncode, p.stderr.strip()[-300:]))
        result = json.loads(p.stdout.strip().splitlines()[-1])
    except TimeoutError:
        raise
    except (OSError, subprocess.SubprocessError, ValueError, IndexError) as error:
        if isinstance(error, subprocess.TimeoutExpired):
            output = error.stdout or ""
            if isinstance(output, bytes):
                output = output.decode(errors="replace")
        if "walk-started" in output.splitlines():
            raise TrialError("the browser stopped before reporting the trial pages") from None
        return {"state": "not_run", "reason": str(error)}
    finally:
        remove_browser()
        request.unlink()
        script.unlink()
    if result["broken"]:
        raise TrialError("%d of %d pages could not use the server's answers: %s" % (
            len(result["broken"]), result["opened"], json.dumps(result["broken"][:5])))
    return {"state": "passed", **{key: result[key] for key in ("opened", "not_opened", "slow")}}


def trial(fcd, data, options, browser_image="", binding=None):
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
            queues = use(reader, event["instance_id"], binding)
            result["projects"] = len(queues)
            result.update(reads=reader.reads, slowest_read=reader.slowest, slowest_seconds=round(reader.slowest_seconds, 2))
            if browser_image:
                doing = "opening pages"
                opening = time.monotonic()
                result["pages"] = open_pages(reader, event["instance_id"], queues, browser_image, data)
                result["pages"]["seconds"] = round(time.monotonic() - opening, 2)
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
    p.add_argument("--browser-image", default="", help="page picture image that opens real pages on the copy")
    p.add_argument("--assets", type=Path, help="browser asset binding JSON the site must match")
    p.add_argument("options", nargs="*", help="service options to try, after --")
    a = p.parse_args()
    signal.signal(signal.SIGALRM, out_of_time)
    signal.alarm(LIMIT_SECONDS)
    try:
        require_sealed_network()
        sys.path.insert(0, str(Path(__file__).resolve().parent))
        binding = json.loads(a.assets.read_text()) if a.assets else None
        result = trial(a.fcd, a.data_dir, a.options, a.browser_image, binding)
    except (TrialError, TimeoutError, OSError, sqlite3.Error, subprocess.SubprocessError) as error:
        raise SystemExit(str(error))
    print(json.dumps(result))


if __name__ == "__main__":
    main()
