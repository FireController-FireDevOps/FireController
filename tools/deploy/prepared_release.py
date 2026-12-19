"""Separate image preparation from guarded admission for fresh operations.

Isolated candidate, not a production launcher. The caller supplies reviewed
source verification, image production and the unchanged rollout/window checks.
Only the release lease is held here; build must retain its artifact lease.
No backup lease is acquired during preparation. Private cooperating tree only.
"""
import contextlib
import fcntl
import hashlib
import json
import os
import stat
from pathlib import Path

RECEIPT_LIMIT = 65536


def validate_custody(fd, path):
    a, b = os.fstat(fd), os.stat(path, follow_symlinks=False)
    if not stat.S_ISREG(b.st_mode) or (a.st_dev, a.st_ino) != (b.st_dev, b.st_ino):
        raise ValueError('release lease replaced')


@contextlib.contextmanager
def custody(path):
    fd = os.open(path, os.O_RDWR | os.O_NOFOLLOW)
    try:
        if fd < 3:
            original = fd
            fd = fcntl.fcntl(original, fcntl.F_DUPFD_CLOEXEC, 3)
            os.close(original)
        fcntl.flock(fd, fcntl.LOCK_EX | fcntl.LOCK_NB)
        a, b = os.fstat(fd), os.stat(path, follow_symlinks=False)
        if (a.st_dev, a.st_ino) != (b.st_dev, b.st_ino):
            raise ValueError('release lease replaced')
        yield fd
        b = os.stat(path, follow_symlinks=False)
        if (a.st_dev, a.st_ino) != (b.st_dev, b.st_ino):
            raise ValueError('release lease replaced')
    finally:
        os.close(fd)


def encode_receipt(value):
    raw = json.dumps(value, sort_keys=True, separators=(',', ':'), allow_nan=False).encode()
    if len(raw) > RECEIPT_LIMIT:
        raise ValueError('receipt too large')
    return raw


def durable_new(path, value, *, completion=False):
    raw = encode_receipt(value)
    parent = os.open(path.parent, os.O_RDONLY | os.O_DIRECTORY | os.O_NOFOLLOW)
    try:
        fd = os.open(path.name, os.O_WRONLY | os.O_CREAT | os.O_EXCL | os.O_NOFOLLOW, 0o600, dir_fd=parent)
        try:
            with os.fdopen(fd, 'wb') as out:
                out.write(raw)
                out.flush()
                os.fsync(out.fileno())
            os.fsync(parent)
        except BaseException:
            if completion:
                # Remove a failed completion so the start fence stays the only
                # record. If this unlink fails too, the witness that remains is
                # the same evidence a crash after publication leaves, and
                # admission re-verifies it (see prepared-admission.md).
                os.unlink(path.name, dir_fd=parent)
                with contextlib.suppress(OSError):
                    os.fsync(parent)
            raise
    finally:
        os.close(parent)


def read_regular_metadata(path, limit):
    fd = os.open(path, os.O_RDONLY | os.O_NOFOLLOW | os.O_NONBLOCK)
    try:
        info = os.fstat(fd)
        if not stat.S_ISREG(info.st_mode) or not 1 <= info.st_size <= limit:
            raise ValueError('invalid metadata file')
        raw = bytearray()
        while len(raw) <= limit:
            block = os.read(fd, limit + 1 - len(raw))
            if not block:
                break
            raw.extend(block)
    finally:
        os.close(fd)
    if not raw or len(raw) > limit:
        raise ValueError('invalid metadata size')
    return raw


def manifest_hash(root):
    return hashlib.sha256(read_regular_metadata(root / 'image-manifest.json', RECEIPT_LIMIT)).hexdigest()


def read_receipt(path):
    return json.loads(read_regular_metadata(path, RECEIPT_LIMIT))


def refuse_existing_start(root, name):
    # A dangling symlink or other special entry cannot make a used fence
    # appear fresh. The exclusive durable create remains the commit point.
    if os.path.lexists(root / name):
        raise FileExistsError('operation already started: ' + name)


def prepare(root, release_lease, identity, verify, build):
    """One producer invocation. Any interruption fences this operation forever.

    verify(fd) must verify exact reviewed inputs and return current preimage.
    build(fd) must own artifact custody, reap its tree and validate image output.
    No window check: preparation cannot drain, replace, or hold backup leases.
    """
    root = Path(root)
    with custody(release_lease) as fd:
        if os.path.lexists(root / 'admission-started.json'):
            raise ValueError('admission already started')
        refuse_existing_start(root, 'preparation-started.json')
        before = encode_receipt(verify(fd))
        preimage = json.loads(before)
        # Reserve the exact encoded completion envelope before marking or
        # invoking the producer. A SHA-256 hex digest is always 64 bytes.
        encode_receipt({'identity': identity, 'preimage': preimage, 'manifest_sha256': '0' * 64})
        validate_custody(fd, release_lease)
        if os.path.lexists(root / 'admission-started.json'):
            raise ValueError('admission already started')
        durable_new(root / 'preparation-started.json', {'identity': identity})
        validate_custody(fd, release_lease)
        build(fd)
        if encode_receipt(verify(fd)) != before:
            raise ValueError('preimage changed during preparation')
        receipt = {'identity': identity, 'preimage': preimage,
                   'manifest_sha256': manifest_hash(root)}
        validate_custody(fd, release_lease)
        durable_new(root / 'prepared-image.json', receipt, completion=True)
        # Publication of this witness is ordered after the receipt directory sync.
        validate_custody(fd, release_lease)
        durable_new(root / 'preparation-complete.json', {
            'receipt_sha256': hashlib.sha256(encode_receipt(receipt)).hexdigest(),
        }, completion=True)
        return receipt


def admit(root, release_lease, identity, verify, window, rollout, *, observe_preimage):
    """Fresh custody, exact prepared output and unchanged window before launch.

    A failed window check leaves preparation reusable; it cannot start rollout.
    Once admission-started is durable, no replay, even if rollout raises.
    observe_preimage(fd) refreshes the exact deployment without re-reading OCI.
    rollout(fd) must retain all existing post-acquisition window/preimage guards.
    """
    root = Path(root)
    with custody(release_lease) as fd:
        refuse_existing_start(root, 'admission-started.json')
        completed = read_receipt(root / 'preparation-complete.json')
        receipt = read_receipt(root / 'prepared-image.json')
        if completed != {'receipt_sha256': hashlib.sha256(encode_receipt(receipt)).hexdigest()}:
            raise ValueError('prepared completion witness changed')
        if set(receipt) != {'identity', 'preimage', 'manifest_sha256'}:
            raise ValueError('invalid prepared receipt')
        # Preparation records bounded canonical JSON, not Python's native
        # equality (e.g. a tuple becomes an array, but true is not 1).
        if (encode_receipt(receipt['identity']) != encode_receipt(identity)
                or receipt['manifest_sha256'] != manifest_hash(root)):
            raise ValueError('prepared identity/output changed')
        recorded_preimage = encode_receipt(receipt['preimage'])
        if encode_receipt(verify(fd)) != recorded_preimage:
            raise ValueError('current preimage changed')
        window()
        # Recheck after the potentially slow window observation, under custody.
        if encode_receipt(verify(fd)) != recorded_preimage or manifest_hash(root) != receipt['manifest_sha256']:
            raise ValueError('admission observation changed')
        # Full OCI verification can outlast the prior window observation.
        window()
        validate_custody(fd, release_lease)
        if encode_receipt(observe_preimage(fd)) != recorded_preimage:
            raise ValueError('admission observation changed')
        window()
        validate_custody(fd, release_lease)
        if encode_receipt(observe_preimage(fd)) != recorded_preimage:
            raise ValueError('admission observation changed')
        validate_custody(fd, release_lease)
        if encode_receipt(observe_preimage(fd)) != recorded_preimage:
            raise ValueError('admission observation changed')
        validate_custody(fd, release_lease)
        # A slow final preimage read can consume the natural window. Do not
        # consume the prepared operation unless the window is still open.
        window()
        validate_custody(fd, release_lease)
        # The final window observation can itself outlast the verified
        # preimage. Refresh it before making this operation single-use.
        if encode_receipt(observe_preimage(fd)) != recorded_preimage:
            raise ValueError('admission observation changed')
        validate_custody(fd, release_lease)
        durable_new(root / 'admission-started.json', {'identity': identity})
        validate_custody(fd, release_lease)
        return rollout(fd)
