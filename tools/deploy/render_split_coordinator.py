"""Render only a fresh coordinator; never edit/adopt the reviewed live stage."""
import hashlib
from pathlib import Path
import re


def render(original, fresh_root, expected_sha256, old_root):
    if hashlib.sha256(original).hexdigest()!=expected_sha256 or not re.fullmatch(r'[0-9a-f]{64}',expected_sha256):
        raise ValueError('unqualified coordinator template')
    if not re.fullmatch(r'/root/firecontroller-operations/release-[a-z0-9-]+',fresh_root) or fresh_root==old_root:
        raise ValueError('fresh canonical operation root required')
    text=original.decode()
    prefix,main=text.split("if __name__=='__main__':",1)
    if prefix.count(old_root)!=1:
        raise ValueError('coordinator template must contain exactly one operation root')
    # Preserve the exact reviewed call timeout/reaping, preimage and natural
    # window functions. Only operation root and explicitly reviewed entry change.
    prefix=prefix.replace(old_root,fresh_root)
    return prefix+'''if __name__=='__main__':
 if len(sys.argv)!=2:
  raise SystemExit('explicit split operation mode required')
 review=json.loads((R/'execution-review.json').read_text())
 hashes=json.loads((R/'execution-hashes.json').read_text())
 if review['state']!='independently_reviewed' or review['source']!=SOURCE or review['hashes']!=hashes:
  raise SystemExit('exact independent execution review required')
 if not {'coordinator_split_adapter.py','prepared_release.py','prepared_image_content.py',
         'release/tools/deploy/artifact_retention.py','image.py','rollout.py',
         'canonical-proof.json','release/bin/fcd'} <= set(hashes):
  raise SystemExit('execution manifest is incomplete')
 module_names=('prepared_release','prepared_image_content','coordinator_split_adapter')
 verified_sources={}
 for name,digest in hashes.items():
  target=R/name
  if target.is_symlink() or not target.is_file():
   raise SystemExit('operation input changed: '+name)
  content=target.read_bytes()
  if hashlib.sha256(content).hexdigest()!=digest:
   raise SystemExit('operation input changed: '+name)
  if name in {module+'.py' for module in module_names}:
   verified_sources[name]=content
 # Isolated Python omits the script directory. Use the exact checked bytes
 # instead of modifying sys.path or executing a stale bytecode cache.
 import types
 for name in module_names:
  if name in sys.modules:
   raise SystemExit('operation module already loaded: '+name)
  filename=name+'.py'
  module=types.ModuleType(name)
  module.__file__=str(R/filename)
  sys.modules[name]=module
  exec(compile(verified_sources[filename],module.__file__,'exec',dont_inherit=True),module.__dict__)
 sys.modules['coordinator_split_adapter'].run(globals(),sys.argv[1])
'''

if __name__=='__main__':
    raise SystemExit('Library renderer only; full fresh package/manifest review required')
