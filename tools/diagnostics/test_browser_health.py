import io
import json
from email.message import Message
from pathlib import Path
import tempfile
import unittest
from unittest.mock import Mock, patch
from urllib.error import HTTPError
from urllib.parse import parse_qs, urlsplit

import browser_health


ORIGIN = "https://controller.example.test"
INSTANCE = "instance_" + "a" * 32
PROJECT = "project_" + "b" * 32
TOKEN = "private-fixture-token"
CURSOR = "private-fixture.cursor"
HEARTBEAT = b": keepalive\n\n"


def event_frame(items=(), *, frame_id=CURSOR, page_cursor=CURSOR):
    page = dict(items=list(items), event_cursor=page_cursor, has_more=bool(items))
    return (b"event: project-events\nid: " + frame_id.encode("ascii")
            + b"\ndata: " + json.dumps(page).encode() + b"\n\n")


INITIAL_EVENT = event_frame()
BUSY_ITEM = dict(event_type="job.updated", resource_id="private-fixture-resource",
                 revision=2, event_cursor=CURSOR)


class Response(io.BytesIO):
    status = 200

    def __init__(self, raw, media="application/json"):
        super().__init__(raw)
        self.headers = Message()
        self.headers["Content-Type"] = media


def json_response(value):
    return Response(json.dumps(value).encode())


class ProbeTest(unittest.TestCase):
    def fixture(self, *, numbers=(42, 7), progress=None, stream=None):
        responses = [
            json_response({"status": "ok"}),
            json_response({"status": "ready"}),
            json_response(dict(project_id=PROJECT, configured=True, has_more=False,
                               items=[dict(number=number) for number in numbers])),
        ]
        if numbers:
            if progress is None:
                progress = dict(project_id=PROJECT, items=[
                    dict(pull_number=number, channels=[dict(channel="hosted"), dict(channel="cli")])
                    for number in numbers
                ])
            responses.append(json_response(progress))
        responses.extend([
            json_response(dict(presentation=dict(project_id=PROJECT), event_cursor=CURSOR)),
            stream if stream is not None else Response(INITIAL_EVENT + HEARTBEAT, "text/event-stream"),
        ])
        return Mock(open=Mock(side_effect=responses))

    def run_probe(self, opener):
        return browser_health.probe(ORIGIN, INSTANCE, PROJECT, TOKEN, opener=opener)

    def test_checks_browser_query_and_accepts_idle_heartbeat(self):
        fixture = self.fixture()
        result = self.run_probe(fixture)
        self.assertEqual(result["state"], "healthy")
        self.assertEqual([item["stage"] for item in result["stages"]],
                         ["health", "readiness", "active_queue", "round_progress", "presentation", "event_heartbeat"])
        calls = fixture.open.call_args_list
        self.assertEqual(len(calls), 6)
        for position, call in enumerate(calls):
            request, = call.args
            self.assertEqual(request.get_method(), "GET")
            self.assertEqual(urlsplit(request.full_url).hostname, "controller.example.test")
            self.assertEqual(request.get_header("Authorization"), f"Bearer {TOKEN}" if position >= 2 else None)
            self.assertEqual(request.get_header("X-fc-instance"), INSTANCE if position >= 2 else None)
            self.assertEqual(call.kwargs, {"timeout": 25 if position == 5 else 5})
        request, = calls[3].args
        self.assertTrue(urlsplit(request.full_url).path.endswith("/reviews/rounds/progress"))
        self.assertEqual(parse_qs(urlsplit(request.full_url).query), {
            "pull_numbers": ["7,42"], "view": ["stages"],
        })
        self.assertEqual(request.get_header("X-fc-operation-wait"), "5")
        self.assertEqual(request.get_header("X-fc-review-queue-details"), "v2")
        self.assertEqual(request.get_header("X-fc-review-fix-status"), "v2")
        request, = calls[5].args
        self.assertEqual(parse_qs(urlsplit(request.full_url).query), {"cursor": [CURSOR], "limit": ["25"]})
        self.assertNotIn(TOKEN, json.dumps(result))
        self.assertNotIn(CURSOR, json.dumps(result))

    def test_healthy_process_endpoints_cannot_mask_failed_progress(self):
        fixture = self.fixture()
        fixture.open.side_effect = list(fixture.open.side_effect)[:3] + [
            HTTPError(f"{ORIGIN}/protected", 503, TOKEN, Message(), io.BytesIO(TOKEN.encode())),
        ]
        result = self.run_probe(fixture)
        self.assertEqual(result["state"], "unhealthy")
        failure = result["stages"][-1]
        self.assertEqual((failure["stage"], failure["status"], failure["reason"]),
                         ("round_progress", 503, "http_error"))
        self.assertNotIn(TOKEN, json.dumps(result))

    def test_200_stream_with_no_complete_heartbeat_fails(self):
        for stream in (INITIAL_EVENT, INITIAL_EVENT + b": keepalive\n",
                       INITIAL_EVENT[:-1] + b": keepalive\n\n", HEARTBEAT):
            with self.subTest(stream=stream):
                result = self.run_probe(self.fixture(stream=Response(stream, "text/event-stream")))
                self.assertEqual(result["state"], "unhealthy")
                failure = result["stages"][-1]
                self.assertEqual((failure["stage"], failure["status"], failure["reason"]),
                                 ("event_heartbeat", 200, "stream_ended_before_heartbeat"))

    def test_complete_busy_event_does_not_require_idle_keepalive(self):
        stream = Response(INITIAL_EVENT + event_frame((BUSY_ITEM,)), "text/event-stream")
        result = self.run_probe(self.fixture(stream=stream))
        self.assertEqual(result["state"], "healthy")
        self.assertEqual(result["stages"][-1]["stage"], "event_heartbeat")
        self.assertNotIn(BUSY_ITEM["resource_id"], json.dumps(result))

    def test_incomplete_or_mismatched_busy_event_is_not_delivery_proof(self):
        cases = [
            (event_frame((BUSY_ITEM,))[:-1], "stream_ended_before_heartbeat"),
            (event_frame((BUSY_ITEM,), frame_id="different.fixture"), "invalid_stream_event"),
            (event_frame(({"unknown": TOKEN},)), "invalid_stream_event"),
        ]
        for stream, reason in cases:
            with self.subTest(reason=reason):
                result = self.run_probe(self.fixture(stream=Response(stream, "text/event-stream")))
                self.assertEqual(result["state"], "unhealthy")
                self.assertEqual(result["stages"][-1]["reason"], reason)
                self.assertNotIn(TOKEN, json.dumps(result))

    def test_hostname_encoding_failure_is_redacted_transport_failure(self):
        opener = Mock(open=Mock(side_effect=UnicodeError(TOKEN)))
        result = self.run_probe(opener)
        self.assertEqual(result["state"], "unhealthy")
        self.assertEqual([(item["stage"], item["reason"]) for item in result["stages"]],
                         [("health", "transport_failed")])
        self.assertNotIn(TOKEN, json.dumps(result))

    def test_event_error_and_oversized_frame_fail(self):
        for stream, reason in [
            (INITIAL_EVENT + b"event: error\ndata: private\n\n", "stream_error"),
            (b"x" * (browser_health.MAX_EVENT_LINE + 1), "stream_response_too_large"),
        ]:
            with self.subTest(reason=reason):
                result = self.run_probe(self.fixture(stream=Response(stream, "text/event-stream")))
                self.assertEqual(result["stages"][-1]["reason"], reason)

    def test_empty_active_queue_still_checks_stream(self):
        fixture = self.fixture(numbers=())
        result = self.run_probe(fixture)
        self.assertEqual(result["state"], "healthy")
        self.assertEqual(result["stages"][3],
                         dict(stage="round_progress", status="skipped", reason="empty_active_queue"))
        self.assertEqual(result["stages"][-1]["stage"], "event_heartbeat")
        self.assertEqual(fixture.open.call_count, 5)

    def test_wrong_or_incomplete_project_data_fails(self):
        for project, expected_reason in [("other_project", "invalid_project_response"),
                                         (PROJECT, "incomplete_round_progress")]:
            result = self.run_probe(self.fixture(progress=dict(project_id=project, items=[])))
            self.assertEqual(result["state"], "unhealthy")
            self.assertEqual(result["stages"][-1]["stage"], "round_progress")
            self.assertEqual(result["stages"][-1]["reason"], expected_reason)

    def test_alarm_is_armed_for_whole_stream_read_and_cancelled(self):
        stream = Response(INITIAL_EVENT, "text/event-stream")
        stream.readline = Mock(side_effect=TimeoutError(TOKEN))
        fixture = self.fixture(stream=stream)
        with patch.object(browser_health.signal, "setitimer") as timer:
            result = self.run_probe(fixture)
        self.assertEqual(timer.call_args_list[-2].args, (browser_health.signal.ITIMER_REAL, 25))
        self.assertEqual(timer.call_args_list[-1].args, (browser_health.signal.ITIMER_REAL, 0))
        self.assertEqual(result["stages"][-1]["reason"], "deadline_exceeded")
        self.assertNotIn(TOKEN, json.dumps(result))

    def test_redirect_handler_refuses_to_copy_request_to_another_origin(self):
        handler = browser_health.NoRedirect()
        request = browser_health.Request(f"{ORIGIN}/protected", headers={"Authorization": f"Bearer {TOKEN}"})
        self.assertIsNone(handler.redirect_request(request, None, 302, "", {},
                                                   "https://another.example.test/"))

    def test_redirect_response_reports_stage_failure_without_reading_target(self):
        dispatcher = browser_health.build_opener(
            browser_health.ProxyHandler({}), browser_health.NoRedirect())
        for code in (301, 302, 303, 307, 308):
            with self.subTest(status=code):
                headers = Mock(spec=[])
                body = io.BytesIO()
                fixture = self.fixture()
                fixture.open.side_effect = [
                    json_response({"status": "ok"}),
                    json_response({"status": "ready"}),
                ]

                def open_response(request, **kwargs):
                    if urlsplit(request.full_url).path in ("/healthz", "/readyz"):
                        return next(fixture.open.side_effect)
                    self.assertEqual(request.get_header("Authorization"), f"Bearer {TOKEN}")
                    return dispatcher.error("http", request, body, code, "", headers)

                result = self.run_probe(Mock(open=Mock(side_effect=open_response)))
                self.assertEqual(result["state"], "unhealthy")
                self.assertEqual([item["stage"] for item in result["stages"]],
                                 ["health", "readiness", "active_queue"])
                self.assertEqual(result["stages"][-1]["status"], code)
                self.assertEqual(result["stages"][-1]["reason"], "http_error")
                self.assertEqual(headers.mock_calls, [])
                self.assertTrue(body.closed)
                self.assertNotIn(TOKEN, json.dumps(result))

    def test_binding_and_owner_only_regular_token(self):
        self.assertEqual(browser_health.validate_binding(ORIGIN + "/", INSTANCE, PROJECT), ORIGIN)
        for origin in ("http://controller.example.test", ORIGIN + "/path", ORIGIN + "?",
                       "https://name@controller.example.test", "https://controller.example.test\n"):
            with self.subTest(origin=origin), self.assertRaisesRegex(browser_health.Refuse, "invalid_https_origin"):
                browser_health.validate_binding(origin, INSTANCE, PROJECT)
        with tempfile.TemporaryDirectory() as directory:
            token_path = Path(directory) / "token"
            token_path.write_text(TOKEN + "\n", encoding="ascii")
            token_path.chmod(0o600)
            self.assertEqual(browser_health.read_token(token_path), TOKEN)
            token_path.chmod(0o640)
            with self.assertRaisesRegex(browser_health.Refuse, "credential_file_not_owner_only"):
                browser_health.read_token(token_path)
            alias = Path(directory) / "alias"
            alias.symlink_to(token_path)
            with self.assertRaises(OSError):
                browser_health.read_token(alias)


if __name__ == "__main__":
    unittest.main()
