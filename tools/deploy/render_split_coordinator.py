"""Render only a fresh coordinator; never edit/adopt the reviewed live stage."""
import ast
import hashlib
from pathlib import Path
import re


def render(original, fresh_root, expected_sha256, old_root):
    if hashlib.sha256(original).hexdigest()!=expected_sha256 or not re.fullmatch(r'[0-9a-f]{64}',expected_sha256):
        raise ValueError('unqualified coordinator template')
    root_pattern = r'/root/firecontroller-operations/release-[a-z0-9-]+'
    if (not re.fullmatch(root_pattern, fresh_root) or
            not re.fullmatch(root_pattern, old_root) or fresh_root == old_root):
        raise ValueError('fresh canonical operation root required')
    # Hash the unmodified template first; decoding only affects static rendering.
    text=original.decode('utf-8-sig')
    try:
        statements = ast.parse(text).body
    except SyntaxError as exc:
        raise ValueError('coordinator template is not Python') from exc
    guards = []
    for node in statements:
        if not isinstance(node, ast.If) or not isinstance(node.test, ast.Compare):
            continue
        condition = node.test
        if (isinstance(condition.left, ast.Name) and condition.left.id == '__name__'
                and len(condition.ops) == 1 and isinstance(condition.ops[0], ast.Eq)
                and isinstance(condition.comparators[0], ast.Constant)
                and condition.comparators[0].value == '__main__'):
            guards.append(node)
    if len(guards) != 1 or guards[0] is not statements[-1] or guards[0].orelse:
        raise ValueError('coordinator template must have a single trailing main entry')
    guard = guards[0]
    # Split only Python's physical line endings, retaining their exact bytes.
    lines = re.findall(r'[^\r\n]*(?:\r\n|\r|\n)|[^\r\n]+\Z', text)
    prefix = ''.join(lines[:guard.lineno - 1])
    statements = statements[:-1]
    executable = [
        node for node in statements
        if isinstance(node, ast.Assign)
        and any(isinstance(target, ast.Name) and target.id == 'R'
                for target in node.targets)
    ]
    binding = re.compile(
        r"""^R[ \t]*=[ \t]*Path\([ \t]*(?P<quote>['"])(?P<root>"""
        + root_pattern + r""")(?P=quote)[ \t]*\)[ \t]*(?:\r\n|\r|\n)?\Z""")
    bindings = [(i, match) for i, line in enumerate(lines[:guard.lineno - 1])
                if (match := binding.match(line))]
    root_targets = [
        node for stmt in statements for node in ast.walk(stmt)
        if (isinstance(node, ast.Name) and node.id == 'R'
            and isinstance(node.ctx, (ast.Store, ast.Del)))
        or (isinstance(node, (ast.FunctionDef, ast.AsyncFunctionDef, ast.ClassDef,
                              ast.ExceptHandler))
            and node.name == 'R')
        or (type(node).__name__ in {'MatchAs', 'MatchStar'} and node.name == 'R')
        or (type(node).__name__ == 'MatchMapping' and node.rest == 'R')
        or (isinstance(node, ast.alias) and (node.asname or node.name.split('.')[0]) in {'R', '*'})
        or (isinstance(node, ast.Global) and 'R' in node.names)
    ]
    if (len(bindings) != 1 or len(executable) != 1 or len(root_targets) != 1 or
            root_targets[0] not in executable[0].targets or
            bindings[0][0] + 1 != executable[0].lineno or
            bindings[0][1]['root'] != old_root or prefix.count(old_root) != 1):
        raise ValueError('coordinator template must bind the exact original operation root')
    line_number, match = bindings[0]
    offset = sum(map(len, lines[:line_number]))
    start, end = (offset + position for position in match.span('root'))
    # Preserve the exact reviewed call timeout/reaping, preimage and natural
    # window functions. Only operation root binding and reviewed entry change.
    prefix = prefix[:start] + fresh_root + prefix[end:]
    loader = '''import hashlib, json, sys, types
if len(sys.argv)!=2 or sys.argv[1] not in ('--prepare-reviewed-image','--admit-reviewed-operation'):
 raise SystemExit('explicit split operation mode required')
R, SOURCE = (namespace[key] for key in ('R', 'SOURCE'))
review=json.loads((R/'execution-review.json').read_text())
manifest_bytes=(R/'execution-hashes.json').read_bytes()
hashes=json.loads(manifest_bytes)
if review['state']!='independently_reviewed' or review['source']!=SOURCE or review['hashes']!=hashes:
 raise SystemExit('exact independent execution review required')
if not {'coordinator_split_adapter.py','prepared_release.py','prepared_image_content.py',
        'release/tools/deploy/artifact_retention.py','image.py','rollout.py',
        'canonical-proof.json','release/bin/fcd'} <= set(hashes):
 raise SystemExit('execution manifest is incomplete')
module_paths={'artifact_retention':'release/tools/deploy/artifact_retention.py',
              'prepared_release':'prepared_release.py',
              'prepared_image_content':'prepared_image_content.py',
              'coordinator_split_adapter':'coordinator_split_adapter.py'}
verified_sources={}
for name,digest in hashes.items():
 target=R/name
 if target.is_symlink() or not target.is_file():
  raise SystemExit('operation input changed: '+name)
 if name in module_paths.values():
  content=target.read_bytes()
  checked=hashlib.sha256(content)
 else:
  checked=hashlib.sha256()
  with target.open('rb') as stream:
   while chunk:=stream.read(1024*1024):
    checked.update(chunk)
 if checked.hexdigest()!=digest:
  raise SystemExit('operation input changed: '+name)
 if name in module_paths.values():
  verified_sources[name]=content
# Isolated Python omits the script directory. Use the exact checked bytes
# instead of modifying sys.path or executing a stale bytecode cache.
for name,filename in module_paths.items():
 if name in sys.modules:
  raise SystemExit('operation module already loaded: '+name)
 module=types.ModuleType(name)
 module.__file__=str(R/filename)
 sys.modules[name]=module
 exec(compile(verified_sources[filename],module.__file__,'exec',dont_inherit=True),module.__dict__)
sys.modules['coordinator_split_adapter'].run(namespace,sys.argv[1],manifest_bytes)
'''
    return prefix + '''if __name__=='__main__':
 # Loader state belongs to its own namespace, not the coordinator callbacks.
 exec(''' + repr(loader) + ", {'namespace': globals()})\n"

if __name__=='__main__':
    raise SystemExit('Library renderer only; full fresh package/manifest review required')
