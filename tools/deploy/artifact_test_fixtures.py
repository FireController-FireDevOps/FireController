"""Local, inert fixture helpers for artifact CLI tests."""
from contextlib import contextmanager, redirect_stdout
from pathlib import Path
import tempfile


def temporary_root(test):
    directory = tempfile.TemporaryDirectory()
    test.addCleanup(directory.cleanup)
    return Path(directory.name).resolve(strict=True)


@contextmanager
def captured_report():
    """Capture a text report without a descriptor-less stdout replacement."""
    with tempfile.TemporaryFile(mode="w+", encoding="utf-8") as stream, redirect_stdout(stream):
        yield stream
