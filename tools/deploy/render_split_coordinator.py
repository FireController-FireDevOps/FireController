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
    text=original.decode()
    prefix, _, main = text.partition("if __name__=='__main__':")
    if not main:
        raise ValueError('coordinator template main entry is missing')
    try:
        statements = ast.parse(prefix).body
    except SyntaxError as exc:
        raise ValueError('coordinator template prefix is not Python') from exc
    executable = [
        node for node in statements
        if isinstance(node, ast.Assign)
        and any(isinstance(target, ast.Name) and target.id == 'R'
                for target in node.targets)
    ]
    binding = re.compile(
        r"""^R[ \t]*=[ \t]*Path\([ \t]*(?P<quote>['"])(?P<root>"""
        + root_pattern + r""")(?P=quote)[ \t]*\)[ \t]*$""", re.MULTILINE)
    bindings = list(binding.finditer(prefix))
    if (len(bindings) != 1 or len(executable) != 1 or
            prefix.count('\n', 0, bindings[0].start()) + 1 != executable[0].lineno or
            bindings[0]['root'] != old_root or prefix.count(old_root) != 1):
        raise ValueError('coordinator template must bind the exact original operation root')
    start, end = bindings[0].span('root')
    # Preserve the exact reviewed call timeout/reaping, preimage and natural
    # window functions. Only operation root binding and reviewed entry change.
    prefix = prefix[:start] + fresh_root + prefix[end:]
    return prefix+'''if __name__=='__main__':
 if len(sys.argv)!=2:
  raise SystemExit('explicit split operation mode required')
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
 import types
 for name,filename in module_paths.items():
  if name in sys.modules:
   raise SystemExit('operation module already loaded: '+name)
  module=types.ModuleType(name)
  module.__file__=str(R/filename)
  sys.modules[name]=module
  exec(compile(verified_sources[filename],module.__file__,'exec',dont_inherit=True),module.__dict__)
 sys.modules['coordinator_split_adapter'].run(globals(),sys.argv[1],manifest_bytes)
'''

if __name__=='__main__':
    raise SystemExit('Library renderer only; full fresh package/manifest review required')
