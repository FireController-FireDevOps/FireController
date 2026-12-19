"""Read-only first-stage validation for an operator-provisioned rehearsal volume.

Not an enforcement mechanism. The installer must supply a dedicated thick
(non-overcommitted, non-loop, non-sparse) device outside the protected host
reserve. Launch additionally requires write confinement and mount custody.
"""
from contextlib import contextmanager
from dataclasses import dataclass
import os
from pathlib import Path
import re
import stat


class StorageRefusal(ValueError):
    pass


@dataclass(frozen=True)
class Mount:
    id: int
    device: tuple
    root: str
    target: Path
    options: tuple
    propagation: tuple
    filesystem: str
    super_options: tuple


def unescape(field):
    return re.sub(r'\\([0-7]{3})', lambda m: chr(int(m[1], 8)), field)


def parse_mounts(lines):
    mounts = []
    for line in lines:
        try:
            before, after = line.rstrip('\n').split(' - ', 1)
            mid, _parent, dev, root, target, options, *propagation = before.split(' ')
            fs, _source, super_options = after.split(' ')
            major, minor = map(int, dev.split(':'))
            mounts.append(Mount(int(mid), (major, minor), unescape(root), Path(unescape(target)),
                                tuple(options.split(',')), tuple(propagation), fs,
                                tuple(super_options.split(','))))
        except ValueError as exc:
            raise StorageRefusal('invalid mount topology') from exc
    return mounts


def require_topology(mounts, root, mount_id, device, protected_device, *, require_exec=False):
    """Do not infer exclusive capacity from statvfs or an ordinary directory."""
    selected = [m for m in mounts if m.id == mount_id]
    if len(selected) != 1:
        raise StorageRefusal('unknown rehearsal mount ID')
    m = selected[0]
    if (m.target != root or m.root != '/' or m.device != device
            or device == protected_device or m.filesystem != 'ext4'
            or 'rw' not in m.options or 'rw' not in m.super_options or m.propagation):
        raise StorageRefusal('dedicated private writable ext4 rehearsal mount required')
    if require_exec and 'noexec' in m.options:
        raise StorageRefusal('executable rehearsal mount required before launch')
    if any(other.id != mount_id and
           (other.device == device or other.target == root or root in other.target.parents)
           for other in mounts):
        raise StorageRefusal('aliased, overmounted or nested rehearsal mount')
    return m


def opened_mount_id(fd):
    """Identify a pinned Linux descriptor's mount, not merely its device."""
    try:
        with open(f'/proc/self/fdinfo/{fd}', encoding='ascii') as info:
            ids = [int(line.split()[1]) for line in info if line.startswith('mnt_id:')]
    except (OSError, ValueError, IndexError) as exc:
        raise StorageRefusal('unable to pin rehearsal mount ID') from exc
    if len(ids) != 1 or ids[0] <= 0:
        raise StorageRefusal('unable to pin rehearsal mount ID')
    return ids[0]


@contextmanager
def inspect_candidate(root, *, protected_root, max_bytes, require_exec=False):
    """Pin the inspected mount with a read-only descriptor; no launch."""
    root, protected = Path(root), Path(protected_root)
    try:
        canonical = all(p.is_absolute() and p.resolve() == p for p in (root, protected))
    except (OSError, RuntimeError) as exc:
        raise StorageRefusal('cannot resolve rehearsal and protected paths') from exc
    if not canonical:
        raise StorageRefusal('canonical rehearsal and protected paths required')
    if root == protected or root in protected.parents:
        raise StorageRefusal('protected area is inside rehearsal storage')
    if type(max_bytes) is not int or max_bytes <= 0:
        raise StorageRefusal('positive aggregate volume limit required')
    fd = os.open(root, os.O_RDONLY | os.O_DIRECTORY | os.O_NOFOLLOW | os.O_CLOEXEC)
    try:
        opened = os.fstat(fd)
        if opened.st_uid != os.geteuid() or stat.S_IMODE(opened.st_mode) != 0o700:
            raise StorageRefusal('private operator-owned mount root required')
        mount_id = opened_mount_id(fd)
        with open('/proc/self/mountinfo', encoding='utf-8', errors='surrogateescape', newline="\n") as info:
            mounts = parse_mounts(info)
        protected_dev = protected.stat().st_dev
        device = (os.major(opened.st_dev), os.minor(opened.st_dev))
        require_topology(mounts, root, mount_id, device,
                         (os.major(protected_dev), os.minor(protected_dev)), require_exec=require_exec)
        fs = os.fstatvfs(fd)
        if not 0 < fs.f_blocks * fs.f_frsize <= max_bytes:
            raise StorageRefusal('rehearsal filesystem capacity exceeds configured aggregate limit')
        yield fd
    finally:
        os.close(fd)
