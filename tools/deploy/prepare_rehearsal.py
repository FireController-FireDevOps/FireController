#!/usr/bin/env python3
"""Render the mandatory bounded rehearsal entrypoint for a deployment preparer."""
import json
import hashlib
import re
from pathlib import Path
from artifact_retention import MAX_MANIFEST_BYTES, Refuse, bounded_regular_file
from bounded_rehearsal import validate_custody_paths
from rehearsal_operation import DEFAULT_MAX_DATABASE_BYTES, MAX_REPORT, validate_supervised_paths
from rehearsal_storage_contract import validate_policy

FIELDS = {'root', 'budget_lease', 'source_lease', 'source_lease_uid', 'source_owner_uid', 'lease'}
SCOPED_HELPERS = {'artifact_retention.py','rehearsal_operation.py','owned_group.py','bounded_rehearsal.py',
    'rehearsal_storage.py','rehearsal_storage_contract.py','rehearsal_launch_contract.py'}
INPUTS = {'source', 'source_sha256', 'runner', 'runner_sha256', 'revision', 'operation'}
FAILED_HELPERS={'artifact_retention.py','rehearsal_operation.py','owned_group.py','bounded_rehearsal.py',
    'failed_equivalent.py','supervised_failure.py','supervised_equivalent.py'}


def verify_failed_helpers(package, helpers=FAILED_HELPERS, *, checked_manifest=None):
    manifest = checked_manifest
    if manifest is None:
        manifest = json.loads(bounded_regular_file(package / 'manifest.json', MAX_MANIFEST_BYTES)[0])
    if not isinstance(manifest, dict):
        raise Refuse('invalid failed-cleanup helper manifest')
    hashes=manifest.get('sha256',{})
    if not isinstance(hashes,dict) or not helpers<=set(hashes):
        raise Refuse('incomplete failed-cleanup helper manifest')
    for name in helpers:
        path=package/name
        if path.is_symlink() or not path.is_file() or path.stat().st_size>1024*1024:
            raise Refuse('unsafe failed-cleanup helper')
        if hashlib.sha256(path.read_bytes()).hexdigest()!=hashes[name]:
            raise Refuse('failed-cleanup helper hash mismatch')


def _require_distinct_rehearsal_files(source, runner):
    source, runner = Path(source), Path(runner)
    if source == runner:
        raise Refuse('bounded rehearsal source and runner must use distinct paths')
    if source in runner.parents or runner in source.parents:
        raise Refuse('bounded rehearsal source and runner paths must not contain one another')


def render(config, policy, package, *, checked_manifest=None):
    if not isinstance(config, dict) or not isinstance(policy, dict) or set(policy) not in (FIELDS, FIELDS | {"storage_policy"}):
        raise Refuse('explicit bounded rehearsal policy required')
    package = Path(package)
    if not package.is_absolute() or package.resolve() != package:
        raise Refuse('canonical helper package required')
    if config.get('mode') == 'schema-unchanged':
        if set(config) != {'mode', 'proof'} or not isinstance(config['proof'], dict):
            raise Refuse('explicit schema-unchanged proof required')
        proof = config['proof']
        if proof.get('state') != 'passed' or proof.get('storage_schema_unchanged') is not True or proof.get('new_populated_rehearsal') is not False:
            raise Refuse('schema-unchanged proof does not permit skipping')
        # Preserve evidence; the deployment owner must qualify its source comparison.
        try:
            serialized = json.dumps(proof, sort_keys=True, allow_nan=False)
        except (TypeError, ValueError) as exc:
            raise Refuse('invalid schema-unchanged JSON proof') from exc
        # Self-contained: this mode packages no helpers, so it imports none.
        # A closed or read-only stdout, or a failed write, exits nonzero.
        line = (serialized + '\n').encode()
        return ('# Schema-unchanged deployment: no populated database copied.\n'
                'import fcntl, os\n'
                'try:\n'
                '    if fcntl.fcntl(1, fcntl.F_GETFL) & os.O_ACCMODE not in (os.O_WRONLY, os.O_RDWR):\n'
                '        raise OSError("stdout is not writable")\n'
                f'    view = memoryview({line!r})\n'
                '    while view:\n'
                '        written = os.write(1, view)\n'
                '        if written <= 0:\n'
                '            raise OSError("stdout write made no progress")\n'
                '        view = view[written:]\n'
                'except OSError as error:\n'
                '    raise SystemExit("schema-unchanged proof could not be reported: " + str(error))\n')
    extra={'failed_equivalent_cleanup'} if 'failed_equivalent_cleanup' in config else set()
    if set(config) != INPUTS | {'mode'} | extra or config['mode'] != 'bounded':
        raise Refuse('explicit bounded inputs or schema-unchanged mode required')
    enabled=config.get('failed_equivalent_cleanup',False)
    if type(enabled) is not bool:raise Refuse('explicit failed cleanup boolean required')
    args = dict(policy, **{k:config[k] for k in INPUTS}, supervised=True)
    for name in ('source_lease_uid', 'source_owner_uid'):
        uid = args[name]
        if uid is not None and (type(uid) is not int or not 0 <= uid < 2**32 - 1):
            raise Refuse(f'invalid bounded rehearsal UID: {name}')
    def canonical_path(value, name):
        if not isinstance(value, str) or '\0' in value:
            raise Refuse(f'invalid bounded rehearsal path: {name}')
        path = Path(value)
        try:
            if path.is_absolute() and path.resolve() == path:
                return
        except (OSError, RuntimeError) as exc:
            raise Refuse(f'unresolvable bounded rehearsal path: {name}') from exc
        raise Refuse(f'canonical bounded rehearsal path required: {name}')

    for name in ('root', 'budget_lease', 'source_lease', 'lease', 'source', 'runner'):
        canonical_path(args[name], name)
    _require_distinct_rehearsal_files(args['source'], args['runner'])
    for name, pattern in (('source_sha256', r'[0-9a-f]{64}'),
                          ('runner_sha256', r'[0-9a-f]{64}'),
                          ('revision', r'[0-9a-f]{40}'),
                          ('operation', r'[a-zA-Z0-9_-]{1,80}')):
        if not isinstance(args[name], str) or not re.fullmatch(pattern, args[name]):
            raise Refuse(f'invalid bounded rehearsal value: {name}')
    validate_custody_paths(args['root'], budget_lease=args['budget_lease'],
                           source_lease=args['source_lease'], lease=args['lease'])
    validate_supervised_paths(Path(args['root']) / args['operation'], Path(args['lease']))
    storage = validate_policy(args.get("storage_policy"), args["runner_sha256"])
    # This is a necessary, not sufficient, bound: runtime still verifies actual
    # free space, executable sizes, filesystem overhead and protected reserve.
    if storage["aggregate_bytes"] <= DEFAULT_MAX_DATABASE_BYTES + MAX_REPORT:
        raise Refuse("storage policy cannot fit the generated database cap and report")
    args["max_database_bytes"] = DEFAULT_MAX_DATABASE_BYTES
    for name in ("launcher", "protected_root"):
        canonical_path(storage[name], f"storage_policy.{name}")
    root = Path(args['root'])
    external_paths = {name: args[name] for name in ('source', 'runner', 'lease')}
    external_paths.update({f'storage_policy.{name}': storage[name]
                           for name in ('launcher', 'protected_root')})
    for name, value in external_paths.items():
        path = Path(value)
        if path == root or root in path.parents:
            raise Refuse(f'rehearsal root overlaps protected path: {name}')
    verify_failed_helpers(package, SCOPED_HELPERS | FAILED_HELPERS, checked_manifest=checked_manifest)
    if enabled:
        args.update(observe_supervised_failure=True,discard_failed_equivalent=True)
    try:
        serialized = json.dumps(args, sort_keys=True, allow_nan=False)
    except (TypeError, ValueError) as exc:
        raise Refuse('invalid bounded rehearsal JSON arguments') from exc
    return ('import sys,json\n' + 'sys.path.insert(0, ' + repr(str(package)) + ')\n'
            + 'from artifact_retention import require_entrypoint_report, write_report\n'
            + 'from bounded_rehearsal import execute\n'
            + 'require_entrypoint_report()\n'
            + f'write_report(execute(**json.loads({serialized!r})))\n')
