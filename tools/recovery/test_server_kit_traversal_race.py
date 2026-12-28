"""Synthetic directory replacement regressions; no real operator files."""
import os
import tarfile
import unittest
from unittest.mock import patch

import server_kit
import test_server_kit


class ServerKitTraversalRace(unittest.TestCase):
    def setUp(self):
        self.fixture = test_server_kit.ServerKit()
        self.fixture.setUp()
        self.addCleanup(self.fixture.doCleanups)

    def test_selected_operator_root_replaced_at_traversal(self):
        f = self.fixture
        operator = f.root / "operator-hosted-v1"
        protected = f.root / "data"
        original = server_kit.folder_files

        def swap(path, *args):
            if path == operator:
                operator.rename(f.top / "original-operator")
                operator.symlink_to(protected, target_is_directory=True)
            return original(path, *args)

        with patch.object(server_kit, "folder_files", swap):
            kit = f.collect()
        self.assertTrue(any(line.startswith(str(operator) + ":")
                            for line in server_kit.read_kit(kit)["skipped"]))
        with tarfile.open(kit) as archive:
            self.assertFalse(any(n.startswith("files" + str(operator) + "/")
                                 for n in archive.getnames()))

    def test_selected_operator_root_replaced_at_directory_open(self):
        f = self.fixture
        operator = f.root / "operator-hosted-v1"
        protected = f.root / "data"
        walk, open_directory = os.walk, os.open
        replaced = False

        def replace():
            nonlocal replaced
            if not replaced:
                replaced = True
                operator.rename(f.top / "original-operator")
                operator.symlink_to(protected, target_is_directory=True)

        def swap_walk(path, *args, **kwargs):
            if str(path) == str(operator):
                replace()
            return walk(path, *args, **kwargs)

        def swap_open(name, *args, **kwargs):
            parent = kwargs.get("dir_fd")
            if (name == operator.name and parent is not None
                    and os.path.samestat(os.fstat(parent), f.root.stat())):
                replace()
            return open_directory(name, *args, **kwargs)

        with patch("os.walk", swap_walk), patch("os.open", swap_open):
            kit = f.collect()
        self.assertTrue(replaced)
        with tarfile.open(kit) as archive:
            self.assertFalse(any(n.startswith("files" + str(operator) + "/")
                                 for n in archive.getnames()))
        self.assertTrue(any(line.startswith(str(operator) + ":")
                            for line in server_kit.read_kit(kit)["skipped"]))

    def test_ancestor_swapped_at_regular_member_read(self):
        f = self.fixture
        operator = f.root / "operator-hosted-v1"
        child = operator / "nested"
        child.mkdir()
        victim = child / "setting"
        victim.write_text("inside")
        protected = f.root / "data"
        (protected / victim.name).write_text("protected record")
        original = server_kit.folder_files

        def swap(path, *args):
            for item in original(path, *args):
                if item[0] == victim:
                    child.rename(f.top / "original-nested")
                    child.symlink_to(protected, target_is_directory=True)
                yield item

        with patch.object(server_kit, "folder_files", swap):
            # The original anchored directory may still be open, but the
            # name changed, so fail closed instead of publishing its snapshot.
            try:
                kit = f.collect()
            except SystemExit as error:
                self.assertIn("folder changed", str(error))
            else:
                with tarfile.open(kit) as archive:
                    captured = archive.extractfile("files" + str(victim)).read()
                    self.assertNotEqual(captured, b"protected record")
                self.fail("a replaced directory was not rejected")
