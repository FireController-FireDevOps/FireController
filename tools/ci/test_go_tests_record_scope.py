"""Scope and provenance regressions for local race timing records/plans."""
import contextlib
import io
import json
import sys
import tempfile
import unittest
from pathlib import Path
from unittest import mock

from test_go_tests import GO, P


class RecordScopeTests(unittest.TestCase):
    def test_record_rejects_filtered_or_nonrace_before_provider_or_go_calls(self):
        filtered = [
            ["--no-race"],
            ["--run", "^TestOne$"], ["--skip", "TestOne|TestTwo"],
            ["--changed-since", "HEAD"], ["--predeploy-base", "HEAD"],
            ["--shards", "2"], ["--cache"], ["--retry-failed"],
        ]
        with tempfile.TemporaryDirectory() as directory:
            output = Path(directory) / "durations.json"
            output.write_text('{"source":"main CI run 12","packages":{}}')
            before = output.read_bytes()
            for flags in filtered:
                with self.subTest(flags=flags), mock.patch.object(sys, "argv", [
                        "go-tests.py", "run", "--record", "--durations", str(output), *flags]), \
                        mock.patch.object(GO, "go_packages") as go_packages, \
                        mock.patch.dict(GO.os.environ, {"CI": "false"}), contextlib.redirect_stderr(io.StringIO()) as error:
                    with self.assertRaises(SystemExit) as failure:
                        GO.main()
                    self.assertEqual(failure.exception.code, 2)
                    self.assertIn("--record requires a full", error.getvalue())
                    go_packages.assert_not_called()
                    self.assertEqual(output.read_bytes(), before)

    def test_record_allows_unfiltered_selected_whole_packages(self):
        # Stop at package selection to prove the parser accepts this scope
        # without launching Go, acquiring the machine lock, or writing logs.
        class PackageSelectionReached(Exception):
            pass
        with mock.patch.object(sys, "argv", ["go-tests.py", "run", "--record", "--packages", "./internal/backup ./internal/core"]), \
                mock.patch.object(GO, "go_packages", side_effect=PackageSelectionReached) as go_packages:
            with self.assertRaises(PackageSelectionReached):
                GO.main()
            self.assertEqual(go_packages.call_args.args[1], ["./internal/backup", "./internal/core"])
            self.assertEqual(go_packages.call_args.kwargs, {"race": True})

    def test_record_refresh_relabels_changed_measurements_but_not_noop(self):
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            output, logs = root / "durations.json", root / "logs"
            logs.mkdir()
            initial = {"source":"main CI run 12", "supplement":"old donor supplement", "packages": {
                "internal/x":{"seconds": 1.0, "tests":{"TestOne": 1.0}},
                "internal/y":{"seconds": 7.0, "tests":{"TestOther": 7.0}}}}
            output.write_text(json.dumps(initial))
            def timings(value):
                events = [{"Action":"pass","Package":P+"internal/x","Test":"TestOne","Elapsed":value},
                          {"Action":"pass","Package":P+"internal/x","Elapsed":value}]
                (logs / "one.json").write_text("\n".join(map(json.dumps, events))+"\n")
            timings(1.0)
            GO.record(logs, output)
            self.assertEqual(json.loads(output.read_text()), initial)
            timings(2.0)
            GO.record(logs, output)
            actual = json.loads(output.read_text())
            self.assertIn("Manually supplied", actual["source"])
            self.assertIn("unverified", actual["source"])
            self.assertNotIn("supplement", actual)
            self.assertEqual(actual["packages"]["internal/y"], initial["packages"]["internal/y"])
            self.assertEqual(actual["packages"]["internal/x"]["tests"]["TestOne"], 2.0)
            timings(3.0)
            GO.record(logs, output, replace=True, source="Verified develop run 34 attempt 2")
            self.assertEqual(json.loads(output.read_text())["source"], "Verified develop run 34 attempt 2")

    def test_predeploy_does_not_plan_slow_tests_again_as_new_race_units(self):
        package = P + "internal/big"
        record = {package: {"seconds":35.0,"tests":{"TestSlow":20.0,"TestA":5.0,"TestB":5.0,"TestC":5.0}}}
        declared = lambda p: {"TestSlow", "TestA", "TestB", "TestC", "TestAdded"}
        inventory = {package: {name: {"big_test.go"} for name in declared(package)}}
        packages, adjusted, skips, extra = GO.predeploy_split(
            [package], record, [package], 10.0, True, inventory, inventory)
        units = GO.units_for(packages, adjusted, 4, declared, package_skip=skips)
        names = {u["test"] for u in units if "test" in u}
        self.assertEqual(names, {"TestA", "TestB", "TestC", "TestAdded"})
        self.assertEqual(extra, [])
        remainder = next(u for u in units if "remainder" in u)
        self.assertIn("TestSlow", remainder["remainder"])
        for call in GO.invocations(units, [], skips):
            self.assertIn("TestSlow", call["skip"])
        plain, _, plain_skips, plain_units = GO.predeploy_split(
            [package], record, [package], 10.0, False, inventory, inventory)
        self.assertEqual(plain, [])
        self.assertEqual(plain_skips, {})
        self.assertEqual(plain_units, [{"package":package,"seconds":20.0,"test":"TestSlow"}])
