import importlib.util
import contextlib
import copy
import io
import http.client
import json
import os
import subprocess
import tempfile
from unittest import mock
from pathlib import Path
import unittest

spec = importlib.util.spec_from_file_location("deployment", Path(__file__).with_name("kubernetes.py"))
deployment = importlib.util.module_from_spec(spec)
spec.loader.exec_module(deployment)


class CatalogProbeTests(unittest.TestCase):
    def test_staged_file_uses_original_mount_and_effective_identity(self):
        catalog = Path("/operator/catalog.json")
        pod = {"volumes": [{"name": "exact", "hostPath": {"path": "/host"}}],
               "securityContext": {"runAsUser": 1000, "runAsGroup": 1001,
                                   "fsGroup": 1002, "supplementalGroups": [1003]}}
        controller = {"securityContext": {"runAsGroup": 1004}, "volumeMounts": [
            {"mountPath": "/operator", "name": "other"},
            {"mountPath": str(catalog), "subPath": "files/current", "name": "exact"}]}
        probe = {"containers": [{"securityContext": {}}]}
        original = copy.deepcopy(controller)
        self.assertEqual(deployment.catalog_probe(pod, controller, probe, catalog, True), catalog)
        self.assertEqual(probe["containers"][0]["volumeMounts"], [
            {"name": "exact", "mountPath": str(catalog), "readOnly": True, "subPath": "files/current.next"}])
        self.assertEqual(probe["containers"][0]["securityContext"], {"runAsUser": 1000, "runAsGroup": 1004})
        self.assertEqual(probe["securityContext"]["supplementalGroups"], [1002, 1003])
        self.assertEqual(controller, original)


    def test_catalog_failure_reports_separate_mount_coverage_without_paths(self):
        catalog = deployment.PurePosixPath("/operator/catalog.json")
        mount = {"name": "catalog", "mountPath": str(catalog), "subPath": "current.json"}
        controller = {"volumeMounts": [mount]}
        probe = {"volumeMounts": [dict(mount, readOnly=True, subPath="current.json.next")]}
        ordinary = deployment.catalog_probe_failure(catalog, controller, probe)
        self.assertEqual(ordinary, "the new image cannot load /operator/catalog.json as the controller's user; "
                                   "live admission is unchanged")

        other = {"name": "fixture", "mountPath": "/operator/separate"}
        diagnostic = deployment.catalog_probe_failure(catalog, {"volumeMounts": [mount, other]}, probe)
        self.assertIn("credential references on separate controller mounts are outside this preflight's coverage",
                      diagnostic)
        self.assertIn("live admission is unchanged", diagnostic)
        self.assertNotIn(other["mountPath"], diagnostic)


class ProjectEnumerationTests(unittest.TestCase):
    def test_checks_every_page_with_opaque_cursor(self):
        first, second = "project_" + "a" * 32, "project_" + "b" * 32
        api = mock.Mock(side_effect=[
            {"items": [{"id": first}], "has_more": True, "cursor": "a+b=="},
            {"items": [{"id": second}], "has_more": False},
            {"project_id": first, "items": [], "has_more": False},
            {"project_id": second, "items": [], "has_more": False},
        ])
        deployment.require_no_pending_reviews(api)
        base = "/api/v1/projects?limit=7&include_archived=true"
        self.assertEqual(api.call_args_list, [
            mock.call("GET", base),
            mock.call("GET", base + "&cursor=a%2Bb%3D%3D"),
            mock.call("GET", f"/api/v1/projects/{first}/reviews/operations?status=pending&limit=1"),
            mock.call("GET", f"/api/v1/projects/{second}/reviews/operations?status=pending&limit=1"),
        ])

    def test_empty_complete_project_set_is_not_verified_idle(self):
        api = mock.Mock(return_value={"items": [], "has_more": False})
        with self.assertRaisesRegex(RuntimeError, "complete project set"):
            deployment.require_no_pending_reviews(api)
        api.assert_called_once_with("GET", "/api/v1/projects?limit=7&include_archived=true")

    def test_maximum_escaped_project_names_fit_every_page_and_all_projects_are_checked(self):
        projects = [
            {"id": f"project_{index:032x}", "handle": f"project-{index:055x}",
             "name": "&" * 200, "github_repository_id": 9223372036854775807 - index,
             "repository": "a" * 39 + "/" + "b" * 100,
             "archived_at": "2026-12-22T12:34:56.123456789Z"}
            for index in range(32)
        ]
        checked = []
        offsets = {"": 0}
        pages = []

        def api(method, path):
            self.assertEqual(method, "GET")
            if path.startswith("/api/v1/projects?"):
                self.assertEqual(checked, [])
                query = deployment.urllib.parse.parse_qs(deployment.urllib.parse.urlsplit(path).query)
                self.assertEqual(query["include_archived"], ["true"])
                size = int(query["limit"][0])
                offset = offsets[query.get("cursor", [""])[0]]
                end = min(len(projects), offset + size)
                page = {"items": projects[offset:end], "has_more": end < len(projects)}
                if page["has_more"]:
                    cursor = f"{end:04096d}"
                    offsets[cursor] = end
                    page["cursor"] = cursor
                # Go encoding/json escapes '&' to six ASCII bytes; a signed
                # cursor uses a JSON-safe alphabet and may be up to 4096 bytes.
                body = json.dumps(page, separators=(",", ":")).replace("&", "\\u0026").encode()
                self.assertLessEqual(len(body), 16384)
                pages.append(len(page["items"]))
                return json.loads(body)
            project = path.split("/")[4]
            self.assertTrue(path.endswith("/reviews/operations?status=pending&limit=1"))
            checked.append(project)
            return {"project_id": project, "items": [], "has_more": False}

        deployment.require_no_pending_reviews(api)
        self.assertEqual(pages, [7, 7, 7, 7, 4])
        self.assertEqual(checked, [project["id"] for project in projects])

    def test_retained_total_project_budget_refuses_before_operation_reads(self):
        offset = 0

        def api(method, path):
            nonlocal offset
            self.assertEqual(method, "GET")
            self.assertTrue(path.startswith("/api/v1/projects?"))
            end = min(offset + 7, 33)
            items = [{"id": f"project_{index:032x}"} for index in range(offset, end)]
            offset = end
            page = {"items": items, "has_more": offset < 33}
            if page["has_more"]:
                page["cursor"] = str(offset)
            return page

        with self.assertRaisesRegex(RuntimeError, "complete project set"):
            deployment.require_no_pending_reviews(api)
        self.assertEqual(offset, 33)

    def test_pending_operation_on_last_page_blocks_replacement(self):
        first, second = "project_" + "a" * 32, "project_" + "b" * 32
        api = mock.Mock(side_effect=[
            {"items": [{"id": first}], "has_more": True, "cursor": "next"},
            {"items": [{"id": second}], "has_more": False},
            {"project_id": first, "items": [], "has_more": False},
            {"project_id": second, "items": [{"id": "pending"}], "has_more": False},
        ])
        with self.assertRaisesRegex(RuntimeError, "pending review work"):
            deployment.require_no_pending_reviews(api)
        self.assertEqual(api.call_count, 4)

    def test_invalid_continuation_stops_before_operation_reads(self):
        first = "project_" + "a" * 32
        api = mock.Mock(side_effect=[
            {"items": [{"id": first}], "has_more": True, "cursor": "next"},
            {"items": [], "has_more": True},
        ])
        with self.assertRaisesRegex(RuntimeError, "project continuation"):
            deployment.require_no_pending_reviews(api)
        self.assertEqual(api.call_count, 2)

    def test_page_cap_never_silently_shortens_project_inventory(self):
        calls = 0

        def api(method, path):
            nonlocal calls
            self.assertEqual(method, "GET")
            self.assertTrue(path.startswith("/api/v1/projects?"))
            calls += 1
            return {"items": [{"id": f"project_{calls:032x}"}],
                    "has_more": True, "cursor": str(calls)}

        with self.assertRaisesRegex(RuntimeError, "page limit"):
            deployment.require_no_pending_reviews(api)
        self.assertEqual(calls, 5)

    def test_malformed_or_duplicate_inventory_is_not_verified_idle(self):
        project = {"id": "project_" + "a" * 32}
        for pages in (
            [{"items": [project], "has_more": 1}],
            [{"items": [project] * 8, "has_more": False}],
            [{"items": [{"id": "unexpected"}], "has_more": False}],
            [{"items": [project], "has_more": False, "cursor": "unexpected"}],
            [{"items": [], "has_more": True, "cursor": "next"}],
            [{"items": [project], "has_more": True, "cursor": "next"},
             {"items": [project], "has_more": False}],
            [{"items": [project], "has_more": True, "cursor": "next"},
             {"items": [{"id": "project_" + "b" * 32}], "has_more": True, "cursor": "next"}],
            [{"items": [project], "has_more": True, "cursor": "x" * 4097}],
        ):
            with self.subTest(pages=pages):
                api = mock.Mock(side_effect=pages)
                with self.assertRaises(RuntimeError):
                    deployment.require_no_pending_reviews(api)
                self.assertEqual(api.call_count, len(pages))


class CrashLoopRecoveryTests(unittest.TestCase):
    def test_only_confirmed_crashloop_with_unavailable_api_can_replace(self):
        pod = {"metadata": {"ownerReferences": [{"kind": "ReplicaSet", "controller": True, "uid": "fixture-rs"}]},
               "status": {"containerStatuses": [{"name": "controller", "ready": False, "restartCount": 3,
                           "state": {"waiting": {"reason": "CrashLoopBackOff"}}, "lastState": {"terminated": {}}}]}}
        unavailable = mock.Mock(side_effect=deployment.OperatorUnavailable("fixture 503"))
        deployment.require_crashloop(unavailable, {}, [pod], "controller")
        with self.assertRaisesRegex(RuntimeError, "responds"):
            deployment.require_crashloop(mock.Mock(return_value={}), {}, [pod], "controller")
        for deployment_state, pods in (({"status": {"readyReplicas": 1}}, [pod]), ({}, [pod, pod]), ({}, [])):
            with self.assertRaisesRegex(RuntimeError, "exactly one unready"):
                deployment.require_crashloop(unavailable, deployment_state, pods, "controller")
        pod["status"]["containerStatuses"][0]["state"] = {"running": {}}
        with self.assertRaisesRegex(RuntimeError, "CrashLoopBackOff"):
            deployment.require_crashloop(unavailable, {}, [pod], "controller")


class RetentionArgumentTests(unittest.TestCase):
    def test_explicit_dry_run_and_enable_preserve_unrelated_args(self):
        now = ["--data-dir", "/data", "--backup-phase-lease=/backup/phase.lock",
               "--retention-dry-run=false", "-retention-dry-run=true", "--retention-interval=6h"]
        expected = now[:3] + now[-1:]
        self.assertEqual(deployment.retention_args(now, None), now)
        self.assertEqual(deployment.retention_args(now, "dry-run"), expected + ["--retention-dry-run"])
        self.assertEqual(deployment.retention_args(now, "enabled"), expected)
        with self.assertRaises(ValueError):
            deployment.retention_args(now, "unknown-mode")
        with self.assertRaises(ValueError):
            deployment.retention_args("--data-dir=/data", "dry-run")

    def test_retention_changes_refuse_an_argument_terminator(self):
        current = ["--"]
        self.assertIs(deployment.retention_args(current, None), current)
        for mode in ("dry-run", "enabled"):
            with self.subTest(mode=mode), self.assertRaisesRegex(ValueError, "argument terminator"):
                deployment.retention_args(current, mode)


class BackupBudgetArgumentTests(unittest.TestCase):
    def test_cli_budget_preflight_refuses_before_credentials_or_commands(self):
        base = ["kubernetes.py", "--image", "example/controller@sha256:" + "a" * 64,
                "--source-revision", "b" * 40, "--url", "https://controller.example",
                "--instance-id", "fixture", "--credential-file", "/not-read"]
        for options, message in (
            (["--backup-max-bytes", "0"], "managed backup byte budget"),
            (["--backup-max-bytes", "-1"], "managed backup byte budget"),
            (["--backup-max-bytes", str((1 << 40) + 1)], "managed backup byte budget"),
            (["--backup-max-bytes", "not-an-int"], "invalid int value"),
            (["--backup-max-bytes", "1", "--backup-max-bytes", "0"], "managed backup byte budget"),
        ):
            with (self.subTest(options=options), mock.patch("sys.argv", base + options),
                  mock.patch.object(deployment, "rollout_custody_fds", return_value=()),
                  mock.patch.object(Path, "read_text", side_effect=AssertionError("credential read")) as read,
                  mock.patch.object(deployment.subprocess, "run") as run,
                  mock.patch.object(deployment.urllib.request, "build_opener") as opener,
                  mock.patch("sys.stderr", new_callable=io.StringIO) as stderr):
                with self.assertRaises(SystemExit) as refused:
                    deployment.main()
                self.assertEqual(refused.exception.code, 2)
                self.assertIn(message, stderr.getvalue())
                read.assert_not_called()
                run.assert_not_called()
                opener.assert_not_called()

    def test_cli_budget_default_and_boundary_values_pass_preflight(self):
        class ReachedCredential(Exception):
            pass

        base = ["kubernetes.py", "--image", "example/controller@sha256:" + "a" * 64,
                "--source-revision", "b" * 40, "--url", "https://controller.example",
                "--instance-id", "fixture", "--credential-file", "/not-read"]
        for options in ([], ["--backup-max-bytes", "1"], ["--backup-max-bytes", str(1 << 40)],
                        ["--backup-max-bytes", "0", "--backup-max-bytes", "1"]):
            with (self.subTest(options=options), mock.patch("sys.argv", base + options),
                  mock.patch.object(deployment, "rollout_custody_fds", return_value=()),
                  mock.patch.object(Path, "read_text", side_effect=ReachedCredential),
                  mock.patch.object(deployment.subprocess, "run") as run,
                  mock.patch.object(deployment.urllib.request, "build_opener") as opener):
                with self.assertRaises(ReachedCredential):
                    deployment.main()
                run.assert_not_called()
                opener.assert_not_called()

    def test_sets_one_budget_and_preserves_unrelated_args(self):
        now = ["--backup-destination", "/managed-backups", "--backup-max-bytes", "5368709120",
               "--backup-keep", "24", "-backup-max-bytes=1", "--backup-timeout", "10m", "--backup-interval", "1h"]
        expected = ["--backup-destination", "/managed-backups", "--backup-keep", "24", "--backup-timeout", "10m", "--backup-interval", "1h"]
        self.assertEqual(deployment.managed_backup_args(now, "--backup-max-bytes", None), now)
        self.assertEqual(deployment.managed_backup_args(now, "--backup-max-bytes", 16106127360), expected + ["--backup-max-bytes", "16106127360"])
        self.assertEqual(deployment.managed_backup_args(expected, "--backup-max-bytes", 7), expected + ["--backup-max-bytes", "7"])
        self.assertEqual(deployment.managed_backup_args(["--data-dir", "/data", *expected], "--backup-keep", 2),
                         ["--data-dir", "/data", "--backup-destination", "/managed-backups", "--backup-timeout", "10m", "--backup-interval", "1h", "--backup-keep", "2"])
        for bad in (0, -1, True, (1 << 40) + 1):
            with self.assertRaises(ValueError):
                deployment.managed_backup_args(now, "--backup-max-bytes", bad)
        with self.assertRaises(ValueError):
            deployment.managed_backup_args(["--backup-max-bytes"], "--backup-max-bytes", 5)

    def test_backup_limit_edit_preserves_an_unrelated_option_value(self):
        # A relative directory name can begin with a dash.
        current = ["--backup-destination", "--backup-keep", "--backup-keep=3",
                   "--backup-interval", "10m"]
        self.assertEqual(
            deployment.managed_backup_args(current, "--backup-keep", 2),
            ["--backup-destination", "--backup-keep", "--backup-interval", "10m",
             "--backup-keep", "2"])

    def test_retention_edit_requires_existing_complete_schedule(self):
        incomplete = (
            ["--data-dir", "/test-data"],
            ["--backup-destination", "/test-backups", "--backup-interval", "1h"],
            ["--backup-destination", "/test-backups", "--backup-keep", "2"],
            ["--backup-interval", "1h", "--backup-keep", "2"],
            ["--backup-destination=", "--backup-interval", "1h", "--backup-keep", "2"],
        )
        for args in incomplete:
            with self.subTest(args=args), self.assertRaisesRegex(ValueError, "existing complete backup schedule"):
                deployment.managed_backup_args(args, "--backup-keep", 3)
        self.assertEqual(deployment.managed_backup_args(["--data-dir", "/test-data"], "--backup-keep", None),
                         ["--data-dir", "/test-data"])

    def test_budget_changes_refuse_an_argument_terminator(self):
        current = ["--"]
        self.assertIs(deployment.managed_backup_args(current, "--backup-max-bytes", None), current)
        with self.assertRaisesRegex(ValueError, "argument terminator"):
            deployment.managed_backup_args(current, "--backup-max-bytes", 5)


class OptionInventoryTests(unittest.TestCase):
    def test_option_value_is_not_an_unrecognized_option(self):
        help_text = "  -data-dir string\n  -backup-interval duration\n"
        self.assertEqual(deployment.missing_options(
            ["--data-dir", "--ordinary-folder", "-backup-interval=1h"], help_text), [])
        self.assertEqual(deployment.missing_options(
            ["--data-dir", "--ordinary-folder", "--old-option"], help_text), ["old-option"])
        self.assertEqual(deployment.missing_options(
            ["--data-dir", "--ordinary-folder"], "  -backup-interval duration\n"), ["data-dir"])
        with self.assertRaisesRegex(RuntimeError, "argument has no value"):
            deployment.missing_options(["--data-dir"], help_text)


class FixedFlagArgumentTests(unittest.TestCase):
    def test_enable_replaces_existing_spellings_and_disable_removes(self):
        unrelated = ["--data-dir", "/data", "--backup-offsite-health-file", "/operator-health/s3.json"]
        for flags in (deployment.HEALTH_FLAGS, deployment.MERGE_GATE_FLAGS):
            enabled = unrelated + [part for pair in flags.items() for part in pair]
            first, last = list(flags)[0], list(flags)[-1]
            for existing in ([], [first, "/old"], [last[1:] + "=/old"]):
                now = unrelated[:2] + existing + unrelated[2:]
                with self.subTest(flags=flags, existing=existing):
                    self.assertIs(deployment.fixed_flag_args(now, None, flags), now)
                    self.assertEqual(deployment.fixed_flag_args(now, "enable", flags), enabled)
                    self.assertEqual(deployment.fixed_flag_args(now, "disable", flags), unrelated)
            with self.assertRaises(ValueError):
                deployment.fixed_flag_args([first], "enable", flags)

    def test_preserves_values_consumed_by_unrelated_daemon_options(self):
        for flags in (deployment.HEALTH_FLAGS, deployment.MERGE_GATE_FLAGS):
            first = next(iter(flags))
            for option in ("--github-token-file", "-review-catalog", "--backup-offsite-health-file"):
                for value in (first, first[1:] + "=/literal-path"):
                    for mode in ("enable", "disable"):
                        with self.subTest(flags=flags, option=option, value=value, mode=mode):
                            original = [option, value, first, "/old"]
                            expected = [option, value] + deployment.fixed_flag_args([], mode, flags)
                            self.assertEqual(deployment.fixed_flag_args(original, mode, flags), expected)
        with self.assertRaises(ValueError):
            deployment.fixed_flag_args(["--github-token-file"], "enable", deployment.HEALTH_FLAGS)


class RemoteMCPArgumentTests(unittest.TestCase):
    ORIGIN = "https://controller.example"
    UNRELATED = ["--data-dir", "/data", "--remote-mcp-allowed-origin=https://client.example",
                 "--retention-dry-run", "--retention-interval=6h", "--listen=127.0.0.1:8081"]

    def test_omitted_enabled_disabled_and_all_existing_spellings(self):
        for existing in ([], ["--remote-mcp-origin", "https://old.example"],
                         ["--remote-mcp-origin=https://old.example"],
                         ["-remote-mcp-origin", "https://old.example"],
                         ["-remote-mcp-origin=https://old.example"]):
            now = self.UNRELATED[:2] + existing + self.UNRELATED[2:]
            before = now[:]
            with self.subTest(existing=existing):
                self.assertIs(deployment.remote_mcp_args(now, None, self.ORIGIN), now)
                self.assertEqual(deployment.remote_mcp_args(now, "enable", self.ORIGIN + "/"),
                                 self.UNRELATED + ["--remote-mcp-origin", self.ORIGIN])
                self.assertEqual(deployment.remote_mcp_args(now, "disable", self.ORIGIN), self.UNRELATED)
                self.assertEqual(now, before)

    def test_malformed_and_duplicate_selectors_refuse_without_mutating_input(self):
        invalid = [["--remote-mcp-origin"], ["--remote-mcp-origin", "--listen=:8081"],
                   ["--remote-mcp-origin="], ["-remote-mcp-origin", ""],
                   ["--remote-mcp-origin=https://one.example", "-remote-mcp-origin", self.ORIGIN]]
        invalid += [["--remote-mcp-origin=" + value] for value in
                    ("http://localhost", "https://user@host", "https://host/path", "https://host?x=1",
                     "https://host#fragment", "https://host:", "https://host:bad", "https://host:99999",
                     "https://host/ ", "https://[broken", "https://")]
        for now in invalid:
            self.assertIs(deployment.remote_mcp_args(now, None, self.ORIGIN), now)
            for mode in ("enable", "disable"):
                with self.subTest(now=now, mode=mode), self.assertRaises(ValueError):
                    deployment.remote_mcp_args(now, mode, self.ORIGIN)
        for now in ("--remote-mcp-origin=bad", [None]):
            with self.assertRaises(ValueError):
                deployment.remote_mcp_args(now, "enable", self.ORIGIN)

    def test_enable_requires_https_but_disable_allows_loopback_http_service(self):
        with self.assertRaises(ValueError):
            deployment.remote_mcp_args([], "enable", "http://localhost")
        self.assertEqual(deployment.remote_mcp_args([], "disable", "http://localhost"), [])
        with self.assertRaises(ValueError):
            deployment.remote_mcp_args(["--"], "enable", self.ORIGIN)
        with self.assertRaises(ValueError):
            deployment.remote_mcp_args([], "enabled", self.ORIGIN)

    def test_http_enable_refuses_before_credentials_or_external_actions(self):
        argv = ["kubernetes.py", "--image", "example/controller@sha256:" + "a" * 64,
                "--source-revision", "b" * 40, "--url", "http://localhost", "--instance-id", "fixture",
                "--credential-file", "/not-read", "--remote-mcp-mode", "enable"]
        with mock.patch("sys.argv", argv), mock.patch.object(Path, "read_text") as read, mock.patch.object(deployment.subprocess, "run") as run:
            with self.assertRaises(ValueError):
                deployment.main()
            read.assert_not_called()
            run.assert_not_called()


class RemoteMCPForwardingTests(unittest.TestCase):
    def assert_mode(self, command, mode):
        if mode is None:
            self.assertNotIn("--remote-mcp-mode", command)
        else:
            self.assertEqual(command[command.index("--remote-mcp-mode") + 1], mode)

    def test_local_wrapper_forwards_only_explicit_mode(self):
        import deploy
        import browser_asset_binding
        import shlex
        revision = "b" * 40
        digest = "sha256:" + "a" * 64
        package_sha = "c" * 64
        stage = deploy.REMOTE_ROOT + "/" + revision + ".Ab12Cd34"

        def run_command(args, **kwargs):
            if "archive" in args:
                self.assertIn(revision, args)
                Path(args[args.index("--output") + 1]).touch()
            if args[:2] == ["docker", "save"]:
                Path(args[args.index("--output") + 1]).write_bytes(b"image-fixture")
            if "--metadata-file" in args:
                Path(args[args.index("--metadata-file") + 1]).write_text(
                    json.dumps({"containerimage.digest": digest})
                )

        cases = [(None, 0, False), ("enable", 0, False), ("disable", 0, False), (None, 1, False), (None, 0, True)]
        for mode, result, dry_run in cases:
            with self.subTest(mode=mode, result=result, dry_run=dry_run), contextlib.ExitStack() as stack:
                # Run as the pinned child that main() starts after validating the checkout.
                wrapper_run = stack.enter_context(mock.patch.object(deploy, "run", side_effect=run_command))
                outputs = [revision, "fixture-container", "e" * 64, json.dumps({"package_sha256": package_sha})]
                if not dry_run:
                    outputs.extend([revision, stage])
                stack.enter_context(mock.patch.object(deploy, "out", side_effect=outputs))
                stages = mock.Mock()
                stages.send.return_value = result
                send = stack.enter_context(mock.patch.object(deploy, "send_release", stages.send))
                stack.enter_context(mock.patch.object(Path, "read_bytes", return_value=b"fixture-binary"))
                stack.enter_context(mock.patch.object(browser_asset_binding, "source_binding", return_value={}))
                for operation in ("prepare_client_bundles", "refresh_local_clients", "publish_plugin"):
                    stack.enter_context(mock.patch.object(deploy, operation, getattr(stages, operation)))
                lock = stack.enter_context(mock.patch.object(deploy, "local_machine_lock"))
                tmp = Path(stack.enter_context(tempfile.TemporaryDirectory()))
                receipt = tmp / "postflight-receipt.json"
                stack.enter_context(mock.patch.object(deploy, "machine_postflight_receipt", return_value=receipt))
                (tmp / "generation.tar").write_bytes(b"package-fixture")
                settings = tmp / "local-settings.json"
                stack.enter_context(mock.patch.dict(os.environ, {
                    deploy.PINNED_ENV: revision, deploy.WORK_ENV: str(tmp), deploy.PHASE_ENV: "build",
                }))
                settings.write_text(json.dumps({"host": "root@fc.example.net", "url": "https://fc.example.net",
                                                "instance_file": "/srv/fc/instance"}))
                stack.enter_context(contextlib.redirect_stdout(io.StringIO()))
                argv = ["--dry-run"] if dry_run else []
                if mode is not None:
                    argv.extend(["--remote-mcp-mode", mode])
                self.assertEqual(deploy.main(argv), 0)
                if not dry_run:
                    os.environ[deploy.PHASE_ENV] = "host"
                    self.assertEqual(deploy.main(argv), result)
                operations = ["prepare_client_bundles"] if dry_run else ["prepare_client_bundles", "send"]
                if not dry_run and result == 0:
                    operations.extend(["refresh_local_clients", "publish_plugin"])
                self.assertEqual([call[0] for call in stages.mock_calls], operations)
                if not dry_run and result == 0:
                    lock.return_value.held.assert_called_once_with("deploy.py local postflight " + revision)
                    self.assertEqual(json.loads(receipt.read_text()),
                                     {"host": "root@fc.example.net", "source": revision, "plugin_target": None})
                else:
                    lock.assert_not_called()
                commands = [call.args[0] for call in wrapper_run.call_args_list]
                if dry_run:
                    self.assertTrue(all(command[0] != "ssh" for command in commands))
                    self.assertIn("materialize", commands[-1])
                    self.assertFalse(any(command[:2] == ["docker", "save"] for command in commands))
                    send.assert_not_called()
                else:
                    bootstrap = next(command for command in commands if command[0] == "scp")
                    files = ("generation.tar", "assets.json", "image.tar")
                    self.assertFalse(any(str(tmp / name) in bootstrap for name in files))
                    command, payload = send.call_args.args
                    self.assertEqual(payload, tuple(tmp / name for name in files))
                    host = shlex.split(command[-1])
                    self.assertEqual(host[2], stage + "/deploy_host.py")
                    self.assertIn(package_sha, host)
                    self.assert_mode(host, mode)

    def test_host_wrapper_forwards_only_explicit_mode(self):
        import deploy_host
        revision, digest = "b" * 40, "a" * 64
        before = {"spec": {"template": {"metadata": {}, "spec": {"containers": [
            {"name": "controller", "image": "localhost/firecontroller@sha256:" + "c" * 64}]}}}}
        for mode in (None, "enable", "disable"):
            with self.subTest(mode=mode), tempfile.TemporaryDirectory() as directory, contextlib.ExitStack() as stack:
                root = Path(directory)
                instance = root / "instance"
                instance.write_text("fixture-instance")
                snap = root / "snapshot"
                snap.write_bytes(b"fixture-snapshot")
                stack.enter_context(mock.patch.object(deploy_host, "DEPLOY_LOCK", root / "deploy.lock"))
                stack.enter_context(mock.patch.object(deploy_host, "_ensure_helper_generation_lease", return_value=root / "helper.lease"))
                stack.enter_context(mock.patch.object(deploy_host, "INSTANCE_FILE", instance))
                stack.enter_context(mock.patch.object(deploy_host, "URL", "https://fc.example.net"))
                stack.enter_context(mock.patch.object(deploy_host, "sha256", return_value=digest))
                held = [contextlib.nullcontext(mock.Mock(fileno=lambda fd=fd: fd)) for fd in (10, 11, 12)]
                acquire = stack.enter_context(mock.patch.object(deploy_host, "flock_wait", side_effect=held))
                stack.enter_context(mock.patch.object(deploy_host, "kubectl_json", return_value=before))
                stack.enter_context(mock.patch.object(deploy_host, "snapshot", return_value=snap))
                stack.enter_context(mock.patch.object(deploy_host, "rehearse_migration", return_value={}))
                stack.enter_context(mock.patch.object(deploy_host, "_install_helpers_locked"))
                stack.enter_context(mock.patch.object(deploy_host, "_settle_pending_rollout_locked", return_value=None))
                stack.enter_context(mock.patch.object(deploy_host, "_begin_helper_rollout_locked"))
                stack.enter_context(mock.patch.object(deploy_host, "verify", return_value={}))
                stack.enter_context(mock.patch.object(deploy_host, "verify_assets"))
                stack.enter_context(mock.patch.object(deploy_host, "_select_verified_helper_generation_locked",
                                                      return_value={"current": {"source": revision}}))
                stack.enter_context(mock.patch.object(deploy_host, "prune_after_deploy", return_value={}))
                stack.enter_context(mock.patch.object(deploy_host, "log"))
                run = stack.enter_context(mock.patch.object(deploy_host.subprocess, "run", return_value=subprocess.CompletedProcess([], 0, "{}")))
                argv = ["--source", revision, "--image", "localhost/firecontroller@sha256:" + digest,
                        "--fcd", str(root / "fcd"), "--fcd-sha256", digest]
                if mode is not None:
                    argv.extend(["--remote-mcp-mode", mode])
                self.assertEqual(deploy_host.main(argv), 0)
                self.assertEqual([call.args for call in acquire.call_args_list], [
                    (root / "deploy.lock",),
                    (root / "helper.lease",),
                    (deploy_host.PHASE_LOCK,),
                ])
                command = run.call_args.args[0]
                self.assert_mode(command, mode)
                self.assertEqual(command[-3:], ["--kubectl", "k3s", "kubectl"])
                self.assertEqual(run.call_args.kwargs["pass_fds"], (10, 11, 12))
                self.assertEqual(run.call_args.kwargs["env"]["FC_ROLLOUT_CUSTODY_FDS"], "10,11,12")


class DrainDeadlineTests(unittest.TestCase):
    def test_waits_only_until_local_dispatch_finishes(self):
        for active, expected_sleeps in (([0], []), ([1, 1, 0], [2, 2])):
            with self.subTest(active=active):
                states = iter(active)
                clock, sleeps = [0], []

                def sleep(seconds):
                    sleeps.append(seconds)
                    clock[0] += seconds

                forced = deployment.wait_for_drain(
                    lambda: {"draining": True, "active_dispatches": next(states)},
                    600, sleep, lambda: clock[0],
                )
                self.assertFalse(forced)
                self.assertEqual(sleeps, expected_sleeps)

    def test_ten_minute_default_and_short_override_have_a_hard_deadline(self):
        self.assertEqual(deployment.DEFAULT_DRAIN_SECONDS, 600)
        clock = [0]
        def sleep(seconds):
            clock[0] += seconds
        self.assertTrue(deployment.wait_for_drain(lambda: {"draining": True, "active_dispatches": 1}, 3, sleep, lambda: clock[0]))
        self.assertEqual(clock[0], 3)

    def test_transient_read_failure_must_be_followed_by_confirmed_drain(self):
        for failure in (http.client.RemoteDisconnected, deployment.OperatorUnavailable):
            with self.subTest(failure=failure):
                read = mock.Mock(side_effect=[
                    failure(),
                    {"draining": True, "active_dispatches": 0},
                ])
                times = iter([0, 0])
                sleep = mock.Mock()
                self.assertFalse(deployment.wait_for_drain(read, 2, sleep, lambda: next(times)))
                sleep.assert_called_once_with(2)
                with self.assertRaisesRegex(RuntimeError, "did not reconfirm"):
                    deployment.wait_for_drain(
                        mock.Mock(side_effect=failure), 0, mock.Mock(), lambda: 0,
                    )

    def test_invalid_or_cleared_drain_never_looks_safe(self):
        for state in [{}, {"draining": False, "active_dispatches": 0}, {"draining": True, "active_dispatches": -1}, {"draining": True, "active_dispatches": False}]:
            with self.subTest(state=state), self.assertRaises(ValueError):
                deployment.wait_for_drain(lambda: state, 0)


class RecoveryWindowTests(unittest.TestCase):
    def test_transient_gateway_failure_is_rechecked_without_another_replace(self):
        clock = [0]
        calls = [0]
        def read():
            calls[0] += 1
            if calls[0] < 3:
                raise deployment.OperatorUnavailable("HTTP 503")
            return {"instance_id": "original"}, {"draining": False}
        def sleep(seconds):
            clock[0] += seconds
        deployment.wait_for_recovery(read, "original", 3, sleep, lambda: clock[0])
        self.assertEqual(calls[0], 3)
        self.assertEqual(clock[0], 2)

    def test_response_disconnect_retries_until_exact_instance_reopens(self):
        read = mock.Mock(side_effect=[
            http.client.RemoteDisconnected(),
            ({"instance_id": "original"}, {"draining": False}),
        ])
        times = iter([0, 0])
        sleep = mock.Mock()
        deployment.wait_for_recovery(read, "original", 2, sleep, lambda: next(times))
        sleep.assert_called_once_with(1)
        self.assertEqual(read.call_count, 2)

    def test_wrong_instance_fails_immediately_and_closed_admission_is_bounded(self):
        with self.assertRaises(ValueError):
            deployment.wait_for_recovery(lambda: ({"instance_id": "different"}, {"draining": False}), "original", 0)
        with self.assertRaises(RuntimeError):
            deployment.wait_for_recovery(lambda: ({"instance_id": "original"}, {"draining": True}), "original", 0)


class RolloutSequenceTests(unittest.TestCase):
    def exercise(self, forced=False, preflight_failure=False, replace_failure=False, memory=None,
                 remote_mode=None, controller_args=None, observed_args=None, invalid_args=False,
                 retention_mode=None, lease_environment=None, replacement_fds=(), artifact_fds=(),
                 tmp_size=None, require_idle=False, hosted_pending=False, strategy=None, invalid_strategy=False,
                 target_lock=True, running_image="old", running_lock=True, recovery_failure=False,
                 running_identity=True, catalog=None, staged=False, catalog_loads=True, unknown_option=None,
                 picture_mode=None, expected_picture_args=None):
        image = "ghcr.io/example/controller@sha256:" + "a" * 64
        revision = "b" * 40
        original = {"metadata": {"resourceVersion": "7"}, "spec": {
            "replicas": 1, "strategy": copy.deepcopy(strategy or {"type": "Recreate"}), "selector": {"matchLabels": {"app": "fixture"}},
            "template": {"metadata": {"annotations": {"firecontroller.dev/binary-sha256": "old"}}, "spec": {
                "containers": [{"name": "controller", "image": "old", "volumeMounts": [{"name": "private", "mountPath": "/data"}]}, {"name": "proxy", "image": "proxy"}],
                "volumes": [{"name": "private", "hostPath": {"path": "/private"}}]}}}}
        if tmp_size is not None:
            spec = original["spec"]["template"]["spec"]
            spec["containers"][0]["volumeMounts"].append({"name": "scratch", "mountPath": "/tmp"})
            spec["volumes"].append({"name": "scratch", "emptyDir": {"sizeLimit": "512Mi"}})
        if catalog is not None:
            spec = original["spec"]["template"]["spec"]
            spec["containers"][0]["securityContext"] = {"runAsUser": 1234, "runAsGroup": 1235, "privileged": False}
            spec["containers"][0]["volumeMounts"].append({"name": "operator", "mountPath": "/data/operator"})
            spec["volumes"].append({"name": "operator", "hostPath": {"path": str(catalog.parent)}})
        current = copy.deepcopy(original)
        if controller_args is not None:
            original["spec"]["template"]["spec"]["containers"][0]["args"] = controller_args[:]
            current = copy.deepcopy(original)
        actions, http = [], []
        checks = {}
        running_digest = "registry.example.invalid/fixture/controller@sha256:" + "b" * 64
        beside = strategy == deployment.HANDOVER_STRATEGY and target_lock and running_lock and running_identity
        state = {"draining": False, "active_dispatches": 1 if forced else 0}

        class Opener:
            def open(self, request, timeout):
                method, path = request.get_method(), request.full_url.rsplit("/", 1)[-1]
                http.append((method, path))
                if path == "instance":
                    return io.BytesIO(json.dumps({"instance_id": "instance-fixture"}).encode())
                project = "project_" + "a" * 32
                if path.startswith("projects?"):
                    return io.BytesIO(json.dumps({"items": [{"id": project}], "has_more": False}).encode())
                if path.startswith("operations?"):
                    items = [{"id": "pending", "state": "active", "channel": "hosted"}] if hosted_pending else []
                    return io.BytesIO(json.dumps({"project_id": project, "items": items, "has_more": False}).encode())
                if method == "POST": state["draining"] = True
                if method == "DELETE": state["draining"] = False
                return io.BytesIO(json.dumps(state).encode())

        follower = mock.Mock(spec=subprocess.Popen)
        follower.stdout = mock.Mock()
        follower.poll.return_value = None

        def collect_logs(*, timeout):
            self.assertEqual(timeout, 10)
            follower.poll.return_value = 0
            return 'noise\n2026/12/19 12:53:01 INFO daemon_shutdown {"total_ms":1200,"phases_ms":{"http":3}}\n', None

        follower.communicate.side_effect = collect_logs

        def follow(command, **kwargs):
            self.assertEqual(command[command.index("-n") + 2:][:2], ["logs", "-f"])
            self.assertEqual(kwargs.get("pass_fds", ()), artifact_fds)
            return follower

        real_wait_for_recovery = deployment.wait_for_recovery

        def recover(*args):
            if recovery_failure:
                raise RuntimeError("fixture API recovery failed")
            return real_wait_for_recovery(*args)

        def run(command, **kwargs):
            nonlocal current
            args = command[command.index("-n") + 2:]
            expected_fds = replacement_fds if args[0] == "replace" else artifact_fds
            self.assertEqual(kwargs.get("pass_fds", ()), expected_fds)
            actions.append(args)
            if args[:2] == ["get", "deployment"]:
                return subprocess.CompletedProcess(command, 0, json.dumps(current))
            if args[:2] == ["get", "pods"]:
                return subprocess.CompletedProcess(command, 0, json.dumps({"items": [{"metadata": {"name": "old-pod"}, "spec": {"nodeName": "fixture-node", "containers": [{"name": "controller", "image": running_image}, {"name": "proxy", "image": "proxy"}]}, "status": {"phase": "Running", "containerStatuses": [{"name": "controller", "state": {"running": {}}, "imageID": "docker-pullable://" + running_digest}] if running_identity else []}}]}))
            if args[0] == "logs":
                checked = checks[args[1].removeprefix("pod/")]
                locks = target_lock if checked == image else running_lock
                known = ["page-picture-service", "page-picture-origin", "page-pictures-enabled", "data-dir", "listen", "retention-dry-run", "retention-enabled", *(
                    token.lstrip("-").partition("=")[0] for token in [*(controller_args or []), "--remote-mcp-origin"])]
                usage = "".join("  -%s string\n    \tuse it with --%s\n" % (name, unknown_option) for name in known if name != unknown_option)
                return subprocess.CompletedProcess(command, 0, "git version\n" + usage + deployment.LOCK_MARK + ("1" if locks else "0") + "\n"
                                                   + deployment.CATALOG_MARK + ("1" if catalog_loads else "0") + "\n")
            if args[0] == "create":
                pod = json.loads(kwargs["input"])
                check = pod["spec"]["containers"][0]
                if catalog is not None and check["image"] == image:
                    # Only the mount that holds the catalog, as the controller's own user.
                    self.assertEqual(pod["spec"]["volumes"], [{"name": "operator", "hostPath": {"path": str(catalog.parent)}}])
                    self.assertEqual(check["volumeMounts"], [{"name": "operator", "mountPath": "/data/operator", "readOnly": True}])
                    self.assertEqual((check["securityContext"]["runAsUser"], check["securityContext"]["runAsGroup"]), (1234, 1235))
                    self.assertNotIn("privileged", check["securityContext"])
                    self.assertIn("catalog-check --review-catalog /data/operator/catalog.json" + (".next >" if staged else " >"), check["command"][-1])
                else:
                    self.assertNotIn("volumes", pod["spec"])
                    self.assertNotIn("volumeMounts", check)
                self.assertNotIn("env", pod["spec"]["containers"][0])
                self.assertFalse(pod["spec"]["automountServiceAccountToken"])
                self.assertIn(pod["spec"]["containers"][0]["image"], (image, running_digest))
                self.assertIn("/fcd " + deployment.DAEMON_LOCK_CAPABILITY, pod["spec"]["containers"][0]["command"][-1])
                checks[pod["metadata"]["name"]] = pod["spec"]["containers"][0]["image"]
                return subprocess.CompletedProcess(command, int(preflight_failure), "")
            if args[0] == "replace":
                self.assertIn(("POST", "deployment-drain"), http)
                if staged:
                    self.assertEqual(catalog.read_text(), "new", "the replacement started before the catalog switch")
                changed = json.loads(kwargs["input"])
                self.assertEqual(changed["metadata"]["resourceVersion"], "7")
                expected_volumes = copy.deepcopy(original["spec"]["template"]["spec"]["volumes"])
                if tmp_size is not None:
                    expected_volumes[1]["emptyDir"]["sizeLimit"] = tmp_size
                self.assertEqual(changed["spec"]["template"]["spec"]["volumes"], expected_volumes)
                pre_stop = {"preStop": {"sleep": {"seconds": deployment.PRE_STOP_SECONDS}}}
                self.assertEqual(changed["spec"]["template"]["spec"]["containers"][1], dict(original["spec"]["template"]["spec"]["containers"][1], lifecycle=pre_stop))
                self.assertEqual(changed["spec"]["template"]["spec"]["containers"][0]["lifecycle"], pre_stop)
                self.assertEqual(changed["spec"]["strategy"], original["spec"]["strategy"] if beside else {"type": "Recreate"})
                self.assertEqual(changed["spec"]["template"]["metadata"]["annotations"]["firecontroller.dev/source-commit"], revision)
                self.assertNotIn("firecontroller.dev/binary-sha256", changed["spec"]["template"]["metadata"]["annotations"])
                self.assertRegex(changed["spec"]["template"]["metadata"]["annotations"]["firecontroller.dev/rollout-id"], r"^[0-9a-f]{32}$")
                self.assertEqual(changed["spec"]["template"]["spec"]["containers"][0].get("resources", {}).get("limits", {}).get("memory"), memory)
                self.assertEqual(changed["spec"]["template"]["spec"]["containers"][0]["terminationMessagePolicy"], "FallbackToLogsOnError")
                self.assertNotIn("terminationMessagePolicy", changed["spec"]["template"]["spec"]["containers"][1])
                expected_args = controller_args or []
                if remote_mode is not None:
                    expected_args = deployment.remote_mcp_args(expected_args, remote_mode, "https://controller.example")
                if retention_mode is not None:
                    expected_args = deployment.retention_args(expected_args, retention_mode)
                if picture_mode is not None:
                    expected_args = expected_picture_args
                self.assertEqual(changed["spec"]["template"]["spec"]["containers"][0].get("args", []), expected_args)
                current = changed
                current["metadata"]["resourceVersion"] = "8"
                if observed_args is not None:
                    current["spec"]["template"]["spec"]["containers"][0]["args"] = observed_args
                state["draining"] = False
                return subprocess.CompletedProcess(command, int(replace_failure), "")
            return subprocess.CompletedProcess(command, 0, "")

        with tempfile.TemporaryDirectory() as directory:
            credential = Path(directory) / "admin.token"
            credential.write_text("fixture-administrator")
            argv = ["kubernetes.py", "--image", image, "--source-revision", revision, "--url", "https://controller.example", "--instance-id", "instance-fixture", "--credential-file", str(credential), "--drain-seconds", "0"] + (["--memory-limit", memory] if memory else [])
            if tmp_size is not None:
                argv.extend(["--tmp-size-limit", tmp_size])
            if require_idle:
                argv.append("--require-idle")
            if catalog is not None:
                argv.extend(["--review-catalog", "/data/operator/catalog.json"])
            if staged:
                argv.extend(["--switch-review-catalog", str(catalog)])
            if remote_mode is not None:
                argv.extend(["--remote-mcp-mode", remote_mode])
            if picture_mode is not None:
                argv.extend(["--page-picture-mode", picture_mode])
            if retention_mode is not None:
                argv.extend(["--retention-mode", retention_mode])
            output = io.StringIO()
            with (mock.patch("sys.argv", argv),
                  mock.patch.dict(os.environ, lease_environment or {}, clear=True),
                  mock.patch.object(deployment.subprocess, "run", side_effect=run),
                  mock.patch.object(deployment.subprocess, "Popen", side_effect=follow),
                  mock.patch.object(deployment, "wait_for_recovery", side_effect=recover),
                  mock.patch.object(deployment.urllib.request, "build_opener", return_value=Opener()),
                  contextlib.redirect_stdout(output)):
                if invalid_strategy:
                    with self.assertRaises(SystemExit): deployment.main()
                elif invalid_args:
                    with self.assertRaises(ValueError): deployment.main()
                elif recovery_failure:
                    with self.assertRaisesRegex(RuntimeError, "fixture API recovery failed"): deployment.main()
                elif preflight_failure or unknown_option or not catalog_loads or replace_failure or observed_args is not None or (require_idle and (forced or hosted_pending)):
                    with self.assertRaises(RuntimeError): deployment.main()
                else:
                    deployment.main()
                    result = json.loads(output.getvalue())
                    self.assertEqual(result["state"], "deployed")
                    self.assertEqual(result["drain_deadline_reached"], forced)
                    self.assertEqual(result["rollout"], "handover" if beside else "recreate")
                    self.assertEqual(result["daemon_lock"], target_lock)
                    if strategy == deployment.HANDOVER_STRATEGY and not beside:
                        image_kind = "running" if target_lock else "target"
                        self.assertEqual(result["recreate_reason"], image_kind + " image without the daemon lock")
                    else:
                        self.assertNotIn("recreate_reason", result)
                    self.assertEqual([event["total_ms"] for event in result["old_daemon_shutdown"]], [1200])
        if replace_failure or recovery_failure:
            follower.communicate.assert_not_called()
            follower.kill.assert_called_once_with()
            follower.wait.assert_called_once_with(timeout=10)
            follower.stdout.close.assert_called_once_with()
        elif output.getvalue():
            follower.kill.assert_not_called()
            follower.wait.assert_called_once_with(timeout=10)
            follower.stdout.close.assert_called_once_with()
        return actions, http

    def test_first_lock_image_rolls_by_recreate_then_enables_handover(self):
        actions, _ = self.exercise()
        patches = [action for action in actions if action[0] == "patch"]
        self.assertEqual(len(patches), 1)
        self.assertEqual(json.loads(patches[0][patches[0].index("-p") + 1]), {"metadata": {"resourceVersion": "8"}, "spec": {"strategy": deployment.HANDOVER_STRATEGY}})
        replace = next(i for i, action in enumerate(actions) if action[0] == "replace")
        rollout = next(i for i, action in enumerate(actions) if action[0] == "rollout")
        self.assertLess(rollout, actions.index(patches[0]), "strategy changed before the lock-taking image was verified")
        self.assertLess(replace, rollout)

    def test_handover_strategy_rolls_beside_the_old_pod_without_patching(self):
        actions, _ = self.exercise(strategy=deployment.HANDOVER_STRATEGY)
        self.assertFalse(any(action[0] == "patch" for action in actions))
        self.assertEqual(sum(action[0] == "replace" for action in actions), 1)

    def test_rollback_to_an_image_without_the_lock_stops_the_old_pod_first(self):
        actions, _ = self.exercise(strategy=deployment.HANDOVER_STRATEGY, target_lock=False)
        self.assertFalse(any(action[0] == "patch" for action in actions), "rolling strategy restored for a lockless image")

    def test_rolling_strategy_without_a_pullable_identity_uses_recreate(self):
        actions, _ = self.exercise(strategy=deployment.HANDOVER_STRATEGY, running_identity=False)
        self.assertEqual(sum(action[0] == "create" for action in actions), 1)
        self.assertEqual(sum(action[0] == "patch" for action in actions), 1)

    def test_running_image_without_the_lock_is_never_run_beside(self):
        actions, _ = self.exercise(strategy=deployment.HANDOVER_STRATEGY, running_lock=False)
        checked = [action for action in actions if action[0] == "create"]
        self.assertEqual(len(checked), 2, "the running image was not checked")
        # The lock-taking target restores the rolling strategy after its Recreate rollout.
        self.assertEqual(sum(action[0] == "patch" for action in actions), 1)

    def test_running_image_is_checked_only_under_the_rolling_strategy(self):
        actions, _ = self.exercise(running_lock=False)
        self.assertEqual(sum(action[0] == "create" for action in actions), 1)

    def test_unknown_strategy_refuses_before_any_change(self):
        for strategy in ({"type": "RollingUpdate"}, {"type": "RollingUpdate", "rollingUpdate": {"maxSurge": 1, "maxUnavailable": 1}}):
            with self.subTest(strategy=strategy):
                actions, http = self.exercise(strategy=strategy, invalid_strategy=True)
                self.assertEqual([action[0] for action in actions], ["get"])
                self.assertEqual(http, [])

    def test_same_digest_rollout_preserves_private_bindings_and_reports_deadline(self):
        self.exercise()
        self.exercise(forced=True)

    def test_legacy_cli_detaches_only_the_exact_mount_and_rejects_shared_volume(self):
        legacy = {"name": "legacy-cli", "mountPath": "/coderabbit", "readOnly": True}
        data = {"name": "data", "mountPath": "/data"}
        old_volume = {"name": "legacy-cli", "hostPath": {"path": "/legacy", "type": "File"}}
        data_volume = {"name": "data", "hostPath": {"path": "/persisted"}}
        spec = {
            "containers": [{"name": "controller", "volumeMounts": [legacy, data]}],
            "volumes": [old_volume, data_volume],
        }
        self.assertEqual(deployment.detached_coderabbit_bindings(spec, "controller", "legacy-cli"),
                         ([data], [data_volume]))
        self.assertEqual(spec["containers"][0]["volumeMounts"], [legacy, data])
        spec["initContainers"] = [{"name": "bootstrap", "volumeMounts": [legacy]}]
        with self.assertRaises(ValueError):
            deployment.detached_coderabbit_bindings(spec, "controller", "legacy-cli")

    def test_idle_rollout_applies_only_controller_tmp_limit_with_image(self):
        actions, http = self.exercise(tmp_size="1Gi", require_idle=True)
        self.assertEqual(sum(action[0] == "replace" for action in actions), 1)
        self.assertTrue(any(path.startswith("operations?") for _, path in http))

    def test_idle_rollout_aborts_local_timeout_or_pending_hosted_and_reopens(self):
        for args in ({"forced": True}, {"hosted_pending": True}):
            with self.subTest(**args):
                actions, http = self.exercise(require_idle=True, **args)
                self.assertFalse(any(action[0] == "replace" for action in actions))
                self.assertIn(("DELETE", "deployment-drain"), http)

    def test_memory_limit_is_applied_with_the_image(self):
        self.exercise(memory="1Gi")

    def test_remote_mcp_uses_the_guarded_rollout_and_preserves_sibling_settings(self):
        now = RemoteMCPArgumentTests.UNRELATED + ["-remote-mcp-origin=https://old.example"]
        for mode in (None, "enable", "disable"):
            with self.subTest(mode=mode):
                actions, _ = self.exercise(remote_mode=mode, controller_args=now)
                self.assertEqual(sum(action[0] == "replace" for action in actions), 1)
        self.exercise(remote_mode="enable", controller_args=now, memory="1Gi", retention_mode="enabled")

    def test_remote_mcp_checks_actually_observed_args_and_never_replaces_twice(self):
        for mode, observed in (("enable", []), ("disable", ["--remote-mcp-origin=https://old.example"]),
                               ("enable", ["--remote-mcp-origin=https://wrong.example"])):
            with self.subTest(mode=mode, observed=observed):
                actions, http = self.exercise(remote_mode=mode, observed_args=observed)
                self.assertEqual(sum(action[0] == "replace" for action in actions), 1)
                self.assertNotIn(("DELETE", "deployment-drain"), http)

    def test_invalid_remote_mcp_selector_refuses_before_preflight_or_drain(self):
        for now in (["--remote-mcp-origin="], ["--remote-mcp-origin=https://one.example", "-remote-mcp-origin=https://two.example"]):
            actions, http = self.exercise(remote_mode="enable", controller_args=now, invalid_args=True)
            self.assertEqual([action[0] for action in actions], ["get"])
            self.assertEqual(http, [])

    def test_failed_image_check_never_drains_and_removes_its_owned_pod(self):
        actions, http = self.exercise(preflight_failure=True)
        self.assertNotIn(("POST", "deployment-drain"), http)
        self.assertTrue(any(action[0] == "delete" for action in actions))
        self.assertFalse(any(action[0] == "replace" for action in actions))

    def test_page_picture_modes_replace_args_and_preflight_target_image(self):
        unrelated = ["--data-dir", "/data", "--retention-interval=6h"]
        current = unrelated + ["--page-picture-service=http://old:8090",
                               "-page-picture-origin", "http://old", "--page-pictures-enabled=false"]
        enabled = unrelated + ["--page-picture-service=http://firecontroller-page-pictures:8090",
                               "--page-picture-origin=http://127.0.0.1", "--page-pictures-enabled=true"]
        for mode, expected in (("enable", enabled), ("disable", unrelated)):
            with self.subTest(mode=mode):
                actions, http = self.exercise(picture_mode=mode, controller_args=current, expected_picture_args=expected)
                self.assertEqual(sum(action[0] == "replace" for action in actions), 1)
                self.assertIn(("POST", "deployment-drain"), http)

        for option in ("page-picture-service", "page-picture-origin", "page-pictures-enabled"):
            with self.subTest(option=option):
                actions, http = self.exercise(picture_mode="enable", controller_args=unrelated, unknown_option=option)
                self.assertNotIn(("POST", "deployment-drain"), http)
                self.assertFalse(any(action[0] == "replace" for action in actions))

    def test_missing_retained_managed_option_refuses_before_drain(self):
        for option in ("backup-max-bytes", "health-push-url-file", "restore-proof-health-file", "merge-gate-config"):
            with self.subTest(option=option):
                value = "1" if option == "backup-max-bytes" else "/private/value"
                actions, http = self.exercise(controller_args=["--" + option, value], unknown_option=option)
                self.assertNotIn(("POST", "deployment-drain"), http)
                self.assertTrue(any(action[0] == "delete" for action in actions))
                self.assertFalse(any(action[0] == "replace" for action in actions))
        actions, http = self.exercise(controller_args=["--data-dir", "--", "--merge-gate-config=/private/value"],
                                      unknown_option="merge-gate-config")
        self.assertNotIn(("POST", "deployment-drain"), http)
        self.assertFalse(any(action[0] == "replace" for action in actions))

    def test_an_option_the_new_image_does_not_know_stops_before_the_drain(self):
        live = ["--data-dir", "/data", "--merge-gate-config=/operator/merge-gate.json"]
        for refused in ({"unknown_option": "merge-gate-config"},  # already live
                        {"unknown_option": "remote-mcp-origin", "remote_mode": "enable"}):  # added by this rollout
            with self.subTest(refused=refused):
                actions, http = self.exercise(controller_args=live, **refused)
                self.assertNotIn(("POST", "deployment-drain"), http)
                self.assertFalse(any(action[0] == "replace" for action in actions))
        self.exercise(controller_args=live)
        self.assertEqual(deployment.missing_options(["--backup", "-1", "serve", "--data-dir", "/x"], "  -backup-keep int\n  -data-dir string\n"), ["backup"])

    @unittest.skipUnless(os.name == "posix", "inherited POSIX leases")
    def test_refusals_before_the_replacement_leave_the_live_catalog(self):
        with contextlib.ExitStack() as stack:
            custody = tuple(stack.enter_context(tempfile.TemporaryFile()).fileno() for _ in range(3))
            environment = {"FC_ROLLOUT_CUSTODY_FDS": ",".join(map(str, custody))}
            for refusal, live, drained in (({"catalog_loads": False}, "old", False), ({"preflight_failure": True}, "old", False),
                                           ({"require_idle": True, "forced": True}, "old", True),
                                           ({"require_idle": True, "hosted_pending": True}, "old", True), ({}, "new", True)):
                with self.subTest(refusal=refusal), tempfile.TemporaryDirectory() as directory:
                    catalog = Path(directory) / "catalog.json"
                    catalog.write_text("old")
                    catalog.with_name("catalog.json.next").write_text("new")
                    actions, http = self.exercise(catalog=catalog, staged=True, lease_environment=environment,
                                                  replacement_fds=custody, **refusal)
                    self.assertEqual(catalog.read_text(), live)
                    self.assertEqual(catalog.with_name("catalog.json.next").exists(), live == "old")
                    self.assertEqual(any(action[0] == "replace" for action in actions), live == "new")
                    self.assertEqual(("POST", "deployment-drain") in http, drained)

    def test_every_rollout_loads_the_live_catalog_as_the_controller_user(self):
        for loads in (True, False):
            with self.subTest(loads=loads):
                actions, http = self.exercise(catalog=Path("/host/operator/catalog.json"), catalog_loads=loads)
                self.assertEqual(any(action[0] == "replace" for action in actions), loads)
                self.assertEqual(("POST", "deployment-drain") in http, loads)

    def test_failed_api_recovery_releases_log_follower(self):
        self.exercise(recovery_failure=True)

    def test_uncertain_replacement_does_not_reopen_old_admission(self):
        _, http = self.exercise(replace_failure=True)
        self.assertNotIn(("DELETE", "deployment-drain"), http)

    @unittest.skipUnless(os.name == "posix", "inherited POSIX leases")
    def test_only_replace_inherits_rollout_custody(self):
        with contextlib.ExitStack() as stack:
            custody = tuple(stack.enter_context(tempfile.TemporaryFile()).fileno() for _ in range(3))
            self.exercise(lease_environment={"FC_ROLLOUT_CUSTODY_FDS": ",".join(map(str, custody))}, replacement_fds=custody)

    @unittest.skipUnless(os.name == "posix", "inherited POSIX leases")
    def test_invalid_rollout_custody_refuses_before_credentials_or_external_actions(self):
        with tempfile.TemporaryFile() as first, tempfile.TemporaryFile() as second:
            reader, writer = os.pipe()
            self.addCleanup(os.close, reader)
            self.addCleanup(os.close, writer)
            with tempfile.TemporaryFile() as file:
                closed = file.fileno()
            prefix = f"{first.fileno()},{second.fileno()},"
            for raw in ("", "3,4", "3,4,5,6", prefix + " 5", prefix + "2", prefix + "9999999999",
                        prefix + str(first.fileno()), prefix + str(reader), prefix + str(closed)):
                with (self.subTest(raw=raw),
                      mock.patch.dict(os.environ, {"FC_ROLLOUT_CUSTODY_FDS": raw}, clear=True),
                      mock.patch.object(Path, "read_text") as read,
                      mock.patch.object(deployment.subprocess, "run") as run,
                      mock.patch.object(deployment.urllib.request, "build_opener") as opener):
                    with self.assertRaisesRegex(ValueError, "rollout custody"):
                        deployment.main()
                    read.assert_not_called()
                    run.assert_not_called()
                    opener.assert_not_called()


    @unittest.skipUnless(os.name == "posix", "inherited POSIX leases")
    def test_only_replace_inherits_rollout_custody_and_merges_artifact_lease(self):
        with contextlib.ExitStack() as stack:
            fds = tuple(stack.enter_context(tempfile.TemporaryFile()).fileno() for _ in range(4))
            custody, separate = fds[:3], fds[3]
            for artifact, replacement in ((None, custody), (separate, custody + (separate,)),
                                          (custody[1], custody)):
                with self.subTest(artifact=artifact):
                    environment = {"FC_ROLLOUT_CUSTODY_FDS": ",".join(map(str, custody))}
                    if artifact is not None:
                        environment["FC_ARTIFACT_LEASE_FD"] = str(artifact)
                    self.exercise(lease_environment=environment, replacement_fds=replacement,
                                  artifact_fds=() if artifact is None else (artifact,))



class ArtifactLeaseTests(unittest.TestCase):
    def test_absent_environment_preserves_legacy_options(self):
        import os
        from unittest.mock import patch
        with patch.dict(os.environ, {}, clear=True):
            self.assertEqual(deployment.artifact_lease_options(), {})

    def test_invalid_or_closed_descriptor_refuses(self):
        import os
        from unittest.mock import patch
        for value in ("", "0", "2", "-1", "abc", "3.0", "999999999999999"):
            with self.subTest(value=value), patch.dict(os.environ, {"FC_ARTIFACT_LEASE_FD":value}), self.assertRaises(ValueError):
                deployment.artifact_lease_options()
        with tempfile.TemporaryFile() as file:
            closed = file.fileno()
        with patch.dict(os.environ, {"FC_ARTIFACT_LEASE_FD":str(closed)}), self.assertRaises(ValueError):
            deployment.artifact_lease_options()

    @unittest.skipUnless(__import__("os").name == "posix", "inherited POSIX lease")
    def test_real_child_inherits_descriptor(self):
        import os
        import sys
        from unittest.mock import patch
        with tempfile.TemporaryFile() as file, patch.dict(os.environ, {"FC_ARTIFACT_LEASE_FD":str(file.fileno())}):
            options = deployment.artifact_lease_options()
            self.assertEqual(options, {"pass_fds":(file.fileno(),)})
            child = subprocess.run([sys.executable, "-c", "import os; os.fstat(int(os.environ['FC_ARTIFACT_LEASE_FD']))"], **options)
            self.assertEqual(child.returncode,0)

    def test_all_direct_subprocess_sites_preserve_lease(self):
        import ast
        tree=ast.parse(Path(deployment.__file__).read_text())
        calls=[node for node in ast.walk(tree) if isinstance(node,ast.Call) and isinstance(node.func,ast.Attribute) and isinstance(node.func.value,ast.Name) and node.func.value.id=="subprocess"]
        self.assertEqual(len(calls),4)
        for call in calls:
            self.assertTrue(any(keyword.arg is None and isinstance(keyword.value,ast.Call) and isinstance(keyword.value.func,ast.Name) and keyword.value.func.id=="artifact_lease_options" for keyword in call.keywords))

    def test_invalid_lease_refuses_before_any_external_action(self):
        import os
        from unittest.mock import patch
        with patch.dict(os.environ, {"FC_ARTIFACT_LEASE_FD":"invalid"}), patch.object(deployment.subprocess,"run") as run, patch.object(deployment.subprocess,"check_output") as output:
            with self.assertRaises(ValueError):
                deployment.main()
            run.assert_not_called()
            output.assert_not_called()


class PagePictureArgumentTests(unittest.TestCase):
    def test_page_picture_args(self):
        original=["--other","value"]
        enabled=deployment.page_picture_args(original,"enable")
        self.assertEqual(enabled,original+["--page-picture-service=http://firecontroller-page-pictures:8090","--page-picture-origin=http://127.0.0.1","--page-pictures-enabled=true"])
        self.assertEqual(deployment.page_picture_args(enabled,"enable"),enabled)
        self.assertEqual(deployment.page_picture_args(enabled,"disable"),original)
        self.assertIs(deployment.page_picture_args(enabled,None),enabled)
        with self.assertRaises(ValueError):
            deployment.page_picture_args(["--page-picture-service","--other"],"enable")


    def test_preserves_values_of_unrelated_daemon_options(self):
        for flag in ("--github-token-file", "-review-catalog",
                     "--backup-offsite-health-file", "-remote-mcp-allowed-origin"):
            for value in ("--page-pictures-enabled", "-page-picture-origin",
                          "--page-picture-service=http://example"):
                for mode in ("enable", "disable"):
                    with self.subTest(flag=flag, value=value, mode=mode):
                        original = [flag, value, "--page-pictures-enabled=false"]
                        expected = [flag, value] + deployment.page_picture_args([], mode)
                        self.assertEqual(deployment.page_picture_args(original, mode), expected)
        with self.assertRaises(ValueError):
            deployment.page_picture_args(["--github-token-file"], "enable")


    def test_preserves_consumed_terminator_value_but_rejects_real_terminators(self):
        for flag in ("--github-token-file", "-review-catalog"):
            for mode in ("enable", "disable"):
                with self.subTest(flag=flag, mode=mode):
                    original = [flag, "--", "--page-pictures-enabled=false"]
                    expected = [flag, "--"] + deployment.page_picture_args([], mode)
                    self.assertEqual(deployment.page_picture_args(original, mode), expected)
        for original in (["--"], ["--github-token-file", "--", "--"],
                         ["--", "--page-pictures-enabled=false"]):
            for mode in ("enable", "disable"):
                with self.subTest(original=original, mode=mode), self.assertRaises(ValueError):
                    deployment.page_picture_args(original, mode)

    def test_daemon_boolean_grammar(self):
        valid = ("1", "t", "T", "TRUE", "true", "True", "0", "f", "F", "FALSE", "false", "False")
        for value in valid:
            for mode in ("enable", "disable"):
                with self.subTest(value=value, mode=mode):
                    old = ["--other", "value", f"--page-pictures-enabled={value}"]
                    result = deployment.page_picture_args(old, mode)
                    self.assertEqual(result[:2], old[:2])
                    self.assertEqual(result[2:], deployment.page_picture_args([], mode))
        for value in ("", "TRUEE", "TRUEfalse", "true ", "TrUe", "2"):
            with self.subTest(invalid=value), self.assertRaises(ValueError):
                deployment.page_picture_args([f"--page-pictures-enabled={value}"], "disable")


if __name__ == "__main__":
    unittest.main()
