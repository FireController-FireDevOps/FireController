"""Test-only policy and hashed renderer fixture, not executable installation."""
import hashlib
import json
from pathlib import Path

import prepare_rehearsal as prepare


def supply_scoped_policy(package, policy, runner_sha256, *, failure=False):
    policy["storage_policy"] = dict(abi="fc-rehearsal-storage-v1",
        aggregate_bytes=2 * prepare.DEFAULT_MAX_DATABASE_BYTES, protected_root="/synthetic/protected",
        launcher="/synthetic/launcher", launcher_sha256="d"*64,
        qualified_runner_sha256=runner_sha256)
    names = prepare.SCOPED_HELPERS | prepare.FAILED_HELPERS
    hashes = {}
    for name in names:
        body = (Path(prepare.__file__).parent / name).read_bytes()
        (package / name).write_bytes(body)
        hashes[name] = hashlib.sha256(body).hexdigest()
    (package / 'manifest.json').write_text(json.dumps({'sha256': hashes}))
    return hashes
