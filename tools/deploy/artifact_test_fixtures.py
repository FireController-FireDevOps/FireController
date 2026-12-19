"""Local, inert fixture helpers for deploy tests.

Temporary roots are resolved because the helpers refuse noncanonical paths
and CI runs these tests under a symlinked TMPDIR.
"""
from contextlib import contextmanager, redirect_stdout
from pathlib import Path
import tempfile


def temporary_root(test):
    directory = tempfile.TemporaryDirectory()
    test.addCleanup(directory.cleanup)
    return Path(directory.name).resolve(strict=True)


@contextmanager
def temporary_directory():
    """Like tempfile.TemporaryDirectory(), yielding the canonical path."""
    with tempfile.TemporaryDirectory() as directory:
        yield str(Path(directory).resolve(strict=True))


@contextmanager
def captured_report():
    """Capture a text report without a descriptor-less stdout replacement."""
    with tempfile.TemporaryFile(mode="w+", encoding="utf-8") as stream, redirect_stdout(stream):
        yield stream
