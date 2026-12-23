import datetime
import json
import tempfile
import unittest
from pathlib import Path
from unittest.mock import call, patch

import heartbeat


class HeartbeatPackagingTests(unittest.TestCase):
    def test_unit_uses_a_namespace_allowlist_that_can_write_only_results(self):
        unit = Path(__file__).with_name("firecontroller-heartbeat.service").read_text()
        settings = {}
        for line in unit.splitlines():
            if "=" in line and not line.startswith("#"):
                name, value = line.split("=", 1)
                settings.setdefault(name, []).append(value)
        root = "/var/lib/firecontroller"
        config = f"{root}/operator-heartbeat/heartbeats.json"
        script = f"{root}/operator-health-tools/heartbeat.py"
        health = f"{root}/operator-health"
        self.assertEqual(settings["TemporaryFileSystem"], [root + ":ro"])
        self.assertEqual(settings["BindReadOnlyPaths"], [config, script])
        self.assertEqual(settings["BindPaths"], [f"-{health}:{health}:norbind"])
        self.assertEqual(settings["ReadWritePaths"], ["-" + health])
        self.assertEqual(settings["ConditionPathExists"], [config])
        self.assertEqual(settings["ProtectSystem"], ["strict"])
        self.assertNotIn("ExecStartPre", settings)

    def test_missing_mirror_directory_preserves_reachability(self):
        reach = "https://example.invalid/reachability"
        backup = "https://example.invalid/backup"
        with tempfile.TemporaryDirectory() as work:
            config = Path(work, "heartbeats.json")
            health = Path(work, "not-provisioned")
            for backup_url in ("", backup):
                with self.subTest(backup_configured=bool(backup_url)):
                    config.write_text(json.dumps({
                        "reachability_ping_url": reach, "backup_ping_url": backup_url,
                        "backup_instance_id": "instance_" + "1" * 32,
                        "backup_mirrors": ["expected.json"],
                    }))
                    with patch.object(heartbeat, "ready", return_value=True), patch.object(
                        heartbeat, "ping", return_value=True
                    ) as ping:
                        self.assertEqual(heartbeat.main(
                            ["--config", str(config), "--health", str(health), "--readyz", "https://example.invalid/readyz"],
                            now=datetime.datetime(2026, 12, 6, tzinfo=datetime.timezone.utc),
                        ), 0)
                    expected = [call(reach, True, "readyz ok", 10)]
                    if backup_url:
                        expected.append(call(backup, False, "destination 1: health mirror missing", 10))
                    self.assertEqual(ping.call_args_list, expected)
                    self.assertFalse(health.exists())
