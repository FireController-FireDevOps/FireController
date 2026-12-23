import datetime
import http.client
import io
import json
import os
import tempfile
import threading
import unittest
import urllib.error
from contextlib import nullcontext, redirect_stdout
from types import SimpleNamespace
from unittest.mock import call, mock_open, patch

import heartbeat

NOW = datetime.datetime(2026, 12, 6, 0, 0, tzinfo=datetime.timezone.utc)
INSTANCE = "instance_" + "1" * 32
OTHER_INSTANCE = "instance_" + "2" * 32


def expectations(*files):
    return {"backup_instance_id": INSTANCE, "backup_mirrors": list(files)}


def mirror(observed_min_ago, snapshot_min_ago, max_age=10800, label="S3"):
    at = lambda m: (NOW - datetime.timedelta(minutes=m)).strftime("%Y-%m-%dT%H:%M:%S.123456789Z")
    return {"version": 1, "instance_id": INSTANCE, "label": label, "observed_at": at(observed_min_ago), "last_snapshot_at": at(snapshot_min_ago), "max_age_seconds": max_age}


class Server:
    """Mock urllib transport and record ping paths and bodies without sockets."""

    url = "https://example.invalid"

    def __init__(self, ready_status=200):
        self.pings = []
        self.statuses = list(ready_status) if isinstance(ready_status, list) else [ready_status]

    def ready(self, url, timeout):
        status = self.statuses.pop(0) if len(self.statuses) > 1 else self.statuses[0]
        return nullcontext(SimpleNamespace(status=status))

    def ping(self, request, timeout):
        self.pings.append((request.selector, request.data.decode()))
        return nullcontext(SimpleNamespace(status=200))


class HeartbeatTests(unittest.TestCase):
    def setUp(self):
        self.dir = tempfile.TemporaryDirectory()
        self.health = os.path.join(self.dir.name, "health")
        os.mkdir(self.health)
        self.config = os.path.join(self.dir.name, "heartbeats.json")

    def tearDown(self):
        self.dir.cleanup()

    def write(self, name, value):
        with open(os.path.join(self.health, name), "w") as f:
            json.dump(value, f)
        os.chmod(os.path.join(self.health, name), 0o600)

    def run_once(self, server, retry=0, files=("s3.json",)):
        with open(self.config, "w") as f:
            json.dump({"reachability_ping_url": server.url + "/r", "backup_ping_url": server.url + "/b",
                       **expectations(*files)}, f)
        with patch.object(heartbeat.READY_OPENER, "open", side_effect=server.ready), patch.object(
            heartbeat.PING_OPENER, "open", side_effect=server.ping
        ):
            return heartbeat.main(["--config", self.config, "--health", self.health, "--readyz", server.url + "/readyz", "--timeout", "5", "--ready-retry-seconds", str(retry), "--ready-retry-interval", "0.05"], now=NOW)

    def test_healthy_sends_success_pings(self):
        self.write("s3.json", mirror(1, 60))
        self.write("restore-proof.json", {"state": "failed"})  # owned by instance health, ignored here
        server = Server()
        self.assertEqual(self.run_once(server), 0)
        self.assertEqual(sorted(p for p, _ in server.pings), ["/b", "/r"])

    def test_down_or_stale_sends_fail_pings(self):
        self.write("s3.json", mirror(1, 200))
        self.write("google.json", mirror(30, 10, label="Google Drive"))
        server = Server(ready_status=503)
        self.assertEqual(self.run_once(server, files=("s3.json", "google.json")), 0)
        pings = dict(server.pings)
        self.assertIn("/r/fail", pings)
        self.assertEqual(pings["/b/fail"], "destination 1: newest upload 200 min old\ndestination 2: health mirror stale")

    def test_non_object_mirror_sends_one_backup_failure_and_checks_other_files(self):
        config_urls = {
            "reachability_ping_url": "https://example.invalid/r",
            "backup_ping_url": "https://example.invalid/b",
            **expectations("malformed.json", "z-healthy.json", "z-stale.json"),
        }
        with open(self.config, "w") as f:
            json.dump(config_urls, f)
        argv = ["--config", self.config, "--health", self.health,
                "--readyz", "https://example.invalid/readyz"]
        self.write("z-healthy.json", mirror(1, 60))
        self.write("z-stale.json", mirror(30, 10, label="Second destination"))
        for value in (None, [], "invalid", 7, True):
            with self.subTest(value=value):
                self.write("malformed.json", value)
                with patch.object(heartbeat, "ready", return_value=True), patch.object(
                    heartbeat, "ping", return_value=True
                ) as ping:
                    self.assertEqual(heartbeat.main(argv, now=NOW), 0)
                self.assertEqual(ping.call_args_list, [
                    call(config_urls["reachability_ping_url"], True, "readyz ok", 10),
                    call(config_urls["backup_ping_url"], False,
                         "destination 1: unreadable mirror\ndestination 3: health mirror stale", 10),
                ])

    def test_unconvertible_mirror_age_sends_one_failure_and_keeps_other_mirrors(self):
        self.write("z-healthy.json", mirror(1, 60))
        self.write("z-stale.json", mirror(30, 10, label="Second destination"))
        server = Server()
        template = json.dumps(mirror(1, 60, max_age="age-placeholder"))
        for number in ("1e309", "-1e309", "NaN", "Infinity", "-Infinity"):
            with self.subTest(max_age_seconds=number):
                server.pings.clear()
                with open(os.path.join(self.health, "malformed.json"), "w") as f:
                    f.write(template.replace('"age-placeholder"', number))
                os.chmod(os.path.join(self.health, "malformed.json"), 0o600)
                self.assertEqual(self.run_once(server, files=("malformed.json", "z-healthy.json", "z-stale.json")), 0)
                self.assertEqual(server.pings, [
                    ("/r", "readyz ok"),
                    ("/b/fail", "destination 1: unreadable mirror\ndestination 3: health mirror stale"),
                ])

    def test_brief_readyz_gap_is_retried_not_reported(self):
        # A deploy's pod swap: /readyz fails briefly, then answers again.
        self.write("s3.json", mirror(1, 60))
        server = Server(ready_status=[503, 503, 200])
        self.assertEqual(self.run_once(server, retry=1), 0)
        self.assertIn("/r", dict(server.pings))
        self.assertNotIn("/r/fail", dict(server.pings))

    def test_http_response_exceptions_are_failed_checks(self):
        with patch.object(heartbeat.READY_OPENER, "open", side_effect=http.client.HTTPException):
            self.assertFalse(heartbeat.ready_once("https://example.invalid/readyz", 1))
        with patch.object(heartbeat.PING_OPENER, "open", side_effect=http.client.HTTPException) as send:
            self.assertFalse(heartbeat.ping("https://example.invalid/ping", True, "ok", 1))
        self.assertEqual(send.call_count, 2)

    def test_invalid_ping_does_not_stop_other_check_or_print_its_value(self):
        invalid = "https://example.invalid:bad/redacted-endpoint"
        with open(self.config, "w") as f:
            json.dump({"reachability_ping_url": invalid,
                       "backup_ping_url": "https://example.invalid/b", **expectations("s3.json")}, f)
        self.write("s3.json", mirror(1, 60))
        report = io.StringIO()
        with patch.object(heartbeat, "ready", return_value=True), patch.object(
            heartbeat.PING_OPENER, "open", return_value=nullcontext()
        ) as send, redirect_stdout(report):
            self.assertEqual(heartbeat.main(["--config", self.config, "--health", self.health,
                                             "--readyz", "https://example.invalid/readyz"], now=NOW), 1)
        self.assertNotIn(invalid, report.getvalue())
        self.assertEqual(json.loads(report.getvalue()), {
            "reachability": {"ok": True, "sent": False},
            "backup": {"ok": True, "sent": True, "problems": []},
        })
        self.assertEqual(send.call_args.args[0].full_url, "https://example.invalid/b")
        send.assert_called_once()

    def test_ping_request_construction_error_is_handled(self):
        with patch.object(heartbeat.urllib.request, "Request", side_effect=ValueError), patch.object(
            heartbeat.PING_OPENER, "open"
        ) as send:
            self.assertFalse(heartbeat.ping("https://example.invalid/ping", True, "ok", 1))
        send.assert_not_called()

    def test_only_https_ping_requests_are_opened_and_redirects_are_refused(self):
        with patch.object(heartbeat.PING_OPENER, "open", return_value=nullcontext()) as send:
            self.assertFalse(heartbeat.ping("http://example.invalid/ping", True, "ok", 1))
            send.assert_not_called()
            self.assertTrue(heartbeat.ping("https://example.invalid/ping?mode=status", False, "down", 1))
        self.assertEqual(send.call_args.args[0].full_url, "https://example.invalid/ping/fail?mode=status")
        self.assertIsNone(heartbeat.NoRedirect().redirect_request(
            None, None, 302, "", {}, "http://example.invalid/other"
        ))

    def test_readiness_requires_direct_200(self):
        endpoint = "https://example.invalid/readyz"
        self.assertTrue(any(isinstance(handler, heartbeat.NoRedirect)
                            for handler in heartbeat.READY_OPENER.handlers))
        moved = urllib.error.HTTPError(endpoint, 302, "Found", {}, None)
        with patch.object(heartbeat.READY_OPENER, "open", side_effect=moved) as check:
            self.assertFalse(heartbeat.ready_once(endpoint, 1))
        check.assert_called_once_with(endpoint, timeout=1)

    def test_backup_freshness_uses_clock_after_readiness_unless_injected(self):
        # Four minutes old when readiness starts; stale by the time it completes.
        self.write("s3.json", mirror(4, 60))
        server = Server()
        advanced = NOW + datetime.timedelta(minutes=2)
        for injected_now, expected_path in ((None, "/b/fail"), (NOW, "/b")):
            with self.subTest(injected_now=injected_now):
                server.pings.clear()
                with open(self.config, "w") as f:
                    json.dump({"reachability_ping_url": server.url + "/r",
                               "backup_ping_url": server.url + "/b", **expectations("s3.json")}, f)
                with patch.object(heartbeat.datetime, "datetime", wraps=datetime.datetime) as clock:
                    def extended_readiness(*args):
                        clock.now.return_value = advanced
                        return True

                    clock.now.return_value = NOW
                    with patch.object(heartbeat, "ready", side_effect=extended_readiness), patch.object(
                        heartbeat.PING_OPENER, "open", side_effect=server.ping
                    ), patch.object(heartbeat, "record_backup_check"):
                        self.assertEqual(heartbeat.main([
                            "--config", self.config, "--health", self.health,
                            "--readyz", server.url + "/readyz",
                        ], now=injected_now), 0)
                    if injected_now is None:
                        clock.now.assert_called_once_with(datetime.timezone.utc)
                    else:
                        clock.now.assert_not_called()
                self.assertEqual([path for path, _ in server.pings], ["/r", expected_path])

    def test_readiness_tries_once_more_when_interval_exceeds_remaining_window(self):
        elapsed = 0
        endpoint = "https://example.invalid/readyz"

        def sleep(seconds):
            nonlocal elapsed
            elapsed += seconds

        with patch.object(heartbeat.time, "monotonic", side_effect=lambda: elapsed), patch.object(
            heartbeat.time, "sleep", side_effect=sleep
        ) as timer, patch.object(heartbeat, "ready_attempt", side_effect=[False, True]) as probe:
            self.assertTrue(heartbeat.ready(endpoint, timeout=10, retry_seconds=4, interval=15))
        timer.assert_called_once_with(2)
        self.assertEqual([call(*c.args) for c in probe.call_args_list], [call(endpoint, 4), call(endpoint, 2)])

    def test_readiness_rejects_late_success_and_does_not_probe_after_oversleep(self):
        endpoint = "https://example.invalid/readyz"
        for arrivals, responses, expected_calls in (
            ([0, 0, 0, 2, 5], [False, True], [call(endpoint, 4), call(endpoint, 2)]),
            ([0, 0, 0, 4], [False], [call(endpoint, 4)]),
        ):
            with self.subTest(arrivals=arrivals):
                with patch.object(heartbeat.time, "monotonic", side_effect=arrivals), patch.object(
                    heartbeat.time, "sleep"
                ) as timer, patch.object(heartbeat, "ready_attempt", side_effect=responses) as probe:
                    self.assertFalse(heartbeat.ready(endpoint, 10, 4, 15))
                self.assertEqual([call(*c.args) for c in probe.call_args_list], expected_calls)
                timer.assert_called_once_with(2)

    def test_zero_retry_window_probes_immediately_once_with_original_timeout(self):
        endpoint = "https://example.invalid/readyz"
        for status in (False, True):
            with self.subTest(status=status):
                with patch.object(heartbeat.time, "sleep") as timer, patch.object(
                    heartbeat, "ready_attempt", return_value=status
                ) as probe:
                    self.assertEqual(heartbeat.ready(endpoint, 10, 0, 15), status)
                probe.assert_called_once_with(endpoint, 10)
                timer.assert_not_called()

    def test_backup_checks_exact_configured_set_and_instance(self):
        self.write("s3.json", mirror(1, 60))
        self.write("unlisted.json", mirror(1, 60))
        self.assertEqual(heartbeat.backup_problems(self.health, NOW, INSTANCE, ["s3.json", "second.json"]),
                         ["destination 2: health mirror missing"])
        self.write("second.json", {**mirror(1, 60), "instance_id": OTHER_INSTANCE})
        self.assertEqual(heartbeat.backup_problems(self.health, NOW, INSTANCE, ["s3.json", "second.json"]),
                         ["destination 2: wrong backup instance"])
        self.assertEqual(heartbeat.backup_problems(self.health, NOW, INSTANCE, ["s3.json"]), [])
        self.assertEqual(heartbeat.backup_problems(self.health, NOW, None, ["s3.json"]),
                         ["backup instance not configured or invalid"])
        self.assertEqual(heartbeat.backup_problems(self.health, NOW, INSTANCE, ["../s3.json"]),
                         ["backup mirrors not configured or invalid"])
        self.assertEqual(heartbeat.backup_problems(self.health, NOW, INSTANCE, ["s3.json", "s3.json"]),
                         ["backup mirrors not configured or invalid"])

    def test_backup_mirror_freshness_matches_five_minute_boundary(self):
        for when, expected in (
            (NOW - datetime.timedelta(minutes=5), []),
            (NOW - datetime.timedelta(minutes=5, seconds=1), ["destination 1: health mirror stale"]),
            (NOW + datetime.timedelta(seconds=1), ["destination 1: health mirror timestamp is in the future"]),
        ):
            with self.subTest(when=when):
                self.write("s3.json", {**mirror(1, 60), "observed_at": when.strftime("%Y-%m-%dT%H:%M:%SZ")})
                self.assertEqual(heartbeat.backup_problems(self.health, NOW, INSTANCE, ["s3.json"]), expected)

    def test_only_private_regular_expected_mirrors_are_read(self):
        self.write("s3.json", mirror(1, 60))
        source = os.path.join(self.health, "s3.json")
        os.symlink(source, os.path.join(self.health, "linked.json"))
        os.chmod(source, 0o644)
        self.assertEqual(heartbeat.backup_problems(self.health, NOW, INSTANCE, ["s3.json", "linked.json"]),
                         ["destination 1: unreadable mirror", "destination 2: unreadable mirror"])

    def test_readiness_retries_timeouts_within_the_remaining_window(self):
        for responses, window, interval, expected_timeouts, expected in (
            ([None, True], 25, 2, [10, 10], True),
            ([None, None, True], 45, 15, [10, 10, 5], True),
            ([None], 7, 2, [7], False),
        ):
            with self.subTest(responses=responses, window=window):
                elapsed = 0
                outcomes = iter(responses)

                def probe(url, timeout, *, slots):
                    nonlocal elapsed
                    outcome = next(outcomes)
                    elapsed += timeout if outcome is None else 1
                    return outcome

                def sleep(duration):
                    nonlocal elapsed
                    elapsed += duration

                with patch.object(heartbeat.time, "monotonic", side_effect=lambda: elapsed), patch.object(
                    heartbeat.time, "sleep", side_effect=sleep
                ), patch.object(heartbeat, "ready_attempt", side_effect=probe) as attempt:
                    self.assertIs(heartbeat.ready("https://example.invalid/readyz", 10, window, interval), expected)
                self.assertEqual([c.args[1] for c in attempt.call_args_list], expected_timeouts)
                self.assertEqual(len({id(c.kwargs['slots']) for c in attempt.call_args_list}), 1)
                self.assertLessEqual(elapsed, window)

    def test_elapsed_attempt_keeps_capacity_until_actual_worker_completion(self):
        slots = heartbeat.threading.BoundedSemaphore(2)
        pending = []
        def fake_thread(*, target, daemon):
            self.assertTrue(daemon)
            return SimpleNamespace(start=lambda: pending.append(target))

        with patch.object(heartbeat.threading, "Thread", side_effect=fake_thread), patch.object(
            heartbeat.threading, "Event"
        ) as done:
            done.return_value.wait.return_value = False
            probe = unittest.mock.Mock(return_value=True)
            for _ in range(2):
                self.assertIsNone(heartbeat.elapsed_attempt(probe, 1, slots))
            self.assertFalse(slots.acquire(blocking=False))
            pending.pop(0)()
            self.assertTrue(slots.acquire(blocking=False))
            slots.release()
            pending.pop(0)()
            self.assertEqual(probe.call_count, 2)

    def test_bounded_attempt_rejects_late_success_even_if_result_is_already_set(self):
        def synchronous_thread(*, target, daemon):
            self.assertTrue(daemon)
            return SimpleNamespace(start=target)

        with patch.object(heartbeat.threading, "Thread", side_effect=synchronous_thread), patch.object(
            heartbeat.time, "monotonic", side_effect=[0, 4, 4]
        ), patch.object(heartbeat, "ready_once", return_value=True):
            self.assertIsNone(heartbeat.ready_attempt("https://example.invalid/readyz", 3))

    def test_bounded_readiness_attempt_releases_caller_and_keeps_backup_ping(self):
        self.write("s3.json", mirror(1, 60))
        server = Server()
        actual_attempt = heartbeat.ready_attempt

        def stalled_readiness(url, timeout, *, slots=None):
            with patch.object(heartbeat.threading, "Thread") as worker, patch.object(
                heartbeat.threading, "Event"
            ) as done, patch.object(heartbeat.time, "monotonic", return_value=0):
                done.return_value.wait.return_value = False
                result = actual_attempt(url, timeout, slots=slots)
            worker.assert_called_once()
            self.assertTrue(worker.call_args.kwargs["daemon"])
            done.return_value.wait.assert_called_once_with(timeout)
            self.assertEqual(timeout, 5)
            return result

        # Exercise one outstanding readiness worker here. The separate capacity
        # test verifies that repeated attempts cannot start extra workers.
        with patch.object(heartbeat, "ready_attempt", side_effect=stalled_readiness):
            self.assertEqual(self.run_once(server, retry=0), 0)
        self.assertEqual(server.pings, [
            ("/r/fail", "readyz did not answer 200"),
            ("/b", "offsite backups current"),
        ])

    def test_ping_late_completion_is_not_retried(self):
        def synchronous_thread(*, target, daemon):
            self.assertTrue(daemon)
            return SimpleNamespace(start=target)

        with patch.object(heartbeat.threading, "Thread", side_effect=synchronous_thread), patch.object(
            heartbeat.time, "monotonic", side_effect=[0, 4, 4]
        ), patch.object(heartbeat.PING_OPENER, "open", return_value=nullcontext()) as send:
            self.assertFalse(heartbeat.ping("https://example.invalid/ping", True, "ok", 3))
        send.assert_called_once()

    def test_pending_reachability_ping_does_not_prevent_the_independent_backup_ping(self):
        self.write("s3.json", mirror(1, 60))
        release = threading.Event()
        exited = threading.Event()
        server = Server()
        workers = []
        real_thread = threading.Thread

        def record_thread(*args, **kwargs):
            worker = real_thread(*args, **kwargs)
            workers.append(worker)
            return worker

        with open(self.config, "w") as f:
            json.dump({"reachability_ping_url": server.url + "/r",
                       "backup_ping_url": server.url + "/b", **expectations("s3.json")}, f)

        def send(request, timeout):
            if request.selector == "/r":
                try:
                    release.wait(timeout=2)
                finally:
                    exited.set()
            return server.ping(request, timeout)

        stdout = io.StringIO()
        with redirect_stdout(stdout), patch.object(heartbeat, "ready", return_value=True), patch.object(
            heartbeat.PING_OPENER, "open", side_effect=send
        ) as opener, patch.object(heartbeat.threading, "Thread", side_effect=record_thread):
            try:
                self.assertEqual(heartbeat.main(
                    ["--config", self.config, "--health", self.health, "--readyz", server.url + "/readyz",
                     "--timeout", "0.1"], now=NOW), 1)
                self.assertFalse(exited.is_set())
                self.assertEqual([record.args[0].selector for record in opener.call_args_list], ["/r", "/b"])
            finally:
                release.set()
                for worker in workers:
                    worker.join(timeout=2)
                self.assertFalse(any(worker.is_alive() for worker in workers))
                self.assertTrue(exited.is_set())
        report = json.loads(stdout.getvalue())
        self.assertEqual(report["reachability"], {"ok": True, "sent": False})
        self.assertEqual(report["backup"], {"ok": True, "problems": [], "sent": True})

    def test_each_mirror_is_compared_after_its_own_read_and_future_is_still_rejected(self):
        readings = iter([NOW, NOW + datetime.timedelta(seconds=1), NOW + datetime.timedelta(seconds=2)])
        completed_at = NOW

        def mirror_read(path):
            nonlocal completed_at
            completed_at = next(readings)
            value = mirror(1, 60)
            observed = completed_at
            if os.path.basename(path) == "future.json":
                observed += datetime.timedelta(seconds=1)
            value["observed_at"] = observed.strftime("%Y-%m-%dT%H:%M:%SZ")
            return value

        with patch.object(heartbeat, "read_mirror", side_effect=mirror_read), patch.object(
            heartbeat.datetime, "datetime", wraps=datetime.datetime
        ) as clock:
            clock.now.side_effect = lambda zone: completed_at
            self.assertEqual(heartbeat.backup_problems(
                self.health, None, INSTANCE, ["a.json", "b.json", "future.json"]
            ), ["destination 3: health mirror timestamp is in the future"])
            self.assertEqual(clock.now.call_args_list, [call(datetime.timezone.utc)] * 3)

    def test_decoder_depth_refusal_reports_unreadable_and_continues(self):
        self.write("a.json", {"decoder_fixture": True})
        self.write("b.json", mirror(10, 60, label="Second destination"))
        server = Server()
        decoder = heartbeat.json.loads

        def decode(text, *args, **kwargs):
            if text == '{"decoder_fixture": true}':
                raise RecursionError("synthetic private decoder detail")
            return decoder(text, *args, **kwargs)

        stdout = io.StringIO()
        with redirect_stdout(stdout), patch.object(heartbeat.json, "loads", side_effect=decode):
            self.assertEqual(self.run_once(server, files=("a.json", "b.json")), 0)
        self.assertEqual(dict(server.pings)["/b/fail"],
                         "destination 1: unreadable mirror\ndestination 2: health mirror stale")
        report = json.loads(stdout.getvalue())
        self.assertEqual(report["reachability"], {"ok": True, "sent": True})
        self.assertEqual(report["backup"], {
            "ok": False,
            "problems": ["destination 1: unreadable mirror", "destination 2: health mirror stale"],
            "sent": True,
        })
        self.assertNotIn("synthetic private", stdout.getvalue())

    def test_backup_report_and_ping_use_only_generic_destination_positions(self):
        mirrors = ["synthetic-missing.json", "synthetic-unreadable.json",
                   "synthetic-other.json", "synthetic-stale.json"]
        config = dict(backup_ping_url="https://example.invalid/fixture", **expectations(*mirrors))
        readbacks = [
            FileNotFoundError("synthetic path text"),
            OSError("synthetic unavailable text"),
            {**mirror(1, 60), "instance_id": OTHER_INSTANCE},
            mirror(30, 60, label="synthetic publisher label"),
        ]
        expected = ["destination 1: health mirror missing", "destination 2: unreadable mirror",
                    "destination 3: wrong backup instance", "destination 4: health mirror stale"]
        stdout = io.StringIO()
        with (
            patch("builtins.open", mock_open(read_data=json.dumps(config))),
            patch.object(heartbeat, "read_mirror", side_effect=readbacks),
            patch.object(heartbeat, "ping", return_value=True) as ping,
            patch.object(heartbeat, "record_backup_check"),
            redirect_stdout(stdout),
        ):
            self.assertEqual(heartbeat.main(["--config", "synthetic-config", "--health",
                                             "synthetic-health", "--readyz", "https://example.invalid/readyz"], now=NOW), 0)
        ping.assert_called_once_with(config["backup_ping_url"], False, "\n".join(expected), 10)
        self.assertEqual(json.loads(stdout.getvalue()), {
            "backup": {"ok": False, "problems": expected, "sent": True},
        })

    def test_backup_result_keeps_when_it_started_failing_until_it_passes(self):
        config = {"reachability_ping_url": "", "backup_ping_url": "https://example.invalid/backup"}

        def run(minutes, **settings):
            with open(self.config, "w") as f:
                json.dump({**config, **settings}, f)
            with patch.object(heartbeat, "ping", return_value=True), redirect_stdout(io.StringIO()):
                heartbeat.main(["--config", self.config, "--health", self.health, "--readyz", "unused"],
                               now=NOW + datetime.timedelta(minutes=minutes))
            path = os.path.join(self.health, "heartbeat.json")
            self.assertEqual(os.stat(path).st_mode & 0o777, 0o600)
            with open(path) as f:
                return json.load(f)

        failed = {"version": 1, "observed_at": "2026-12-06T00:00:00Z", "failing_since": "2026-12-06T00:00:00Z",
                  "problem": "backup instance not configured or invalid"}
        self.assertEqual(run(0), failed)
        self.assertEqual(run(5), {**failed, "observed_at": "2026-12-06T00:05:00Z"})
        self.write("s3.json", mirror(0, 200))
        self.assertEqual(run(1, **expectations("s3.json"))["problem"], "destination 1: newest upload too old")
        self.write("s3.json", mirror(0, 5))
        self.assertEqual(run(2, **expectations("s3.json")),
                         {"version": 1, "observed_at": "2026-12-06T00:02:00Z", "failing_since": "", "problem": ""})
        self.assertEqual(sorted(os.listdir(self.health)), ["heartbeat.json", "s3.json"])

    def test_check_config_names_missing_settings_without_values_or_pings(self):
        secret = "https://example.invalid/private"
        for config, code, said in (
                (None, 0, ""),
                ({"reachability_ping_url": secret}, 0, "ok"),
                ({"backup_ping_url": secret}, 3, "backup instance not configured or invalid"),
                ({"backup_ping_url": secret, "backup_instance_id": INSTANCE}, 3, "backup mirrors not configured or invalid"),
                ({"backup_ping_url": secret, **expectations("s3.json")}, 0, "ok"),
                ([secret], 3, "settings file unreadable")):
            with self.subTest(said=said):
                if config is not None:
                    with open(self.config, "w") as f:
                        json.dump(config, f)
                output = io.StringIO()
                with patch.object(heartbeat, "ping") as ping, redirect_stdout(output):
                    self.assertEqual(heartbeat.main(["--check-config", "--config", self.config, "--health", self.health,
                                                     "--readyz", "unused"]), code)
                ping.assert_not_called()
                self.assertEqual(output.getvalue().strip(), said)

    def test_missing_config_does_nothing(self):
        self.assertEqual(heartbeat.main(["--config", self.config, "--health", self.health, "--readyz", "http://127.0.0.1:1/"], now=NOW), 0)


if __name__ == "__main__":
    unittest.main()
