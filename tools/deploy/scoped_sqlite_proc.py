"""Read-only owner witness for a live, independently stopped fixture runner."""
from pathlib import Path
import stat


def _birth(task):
    # comm is parenthesized and may contain spaces or closing parentheses.
    fields = (task / "stat").read_bytes().rsplit(b")", 1)[1].decode("ascii").split()
    return fields[0], int(fields[19])


def observe_stopped_descriptor(pid, fd, *, birth, executable, mount_device):
    """Return native identities, never infer them from strace path labels.

    The harness is responsible for freezing at the relevant syscall stop and
    knowing the exact runner and independently retained mount. This performs
    no stop/attach itself and is unsuitable for observations after reaping.
    """
    if type(pid) is not int or pid <= 0 or type(fd) is not int or fd < 0:
        return None
    task = Path("/proc") / str(pid)
    try:
        before = _birth(task)
        observed_executable = (task / "exe").stat()
        observed_file = (task / "fd" / str(fd)).stat()
        after = _birth(task)
    except (OSError, ValueError, IndexError):
        return None
    if (
        before != after
        or before not in {("t", birth), ("T", birth)}
        or (observed_executable.st_dev, observed_executable.st_ino) != executable
        or not stat.S_ISREG(observed_file.st_mode)
        or observed_file.st_dev != mount_device
    ):
        return None
    return birth, observed_file.st_dev, observed_file.st_ino
