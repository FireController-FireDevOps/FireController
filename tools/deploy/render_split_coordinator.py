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
 for name,digest in hashes.items():
  target=R/name
  if target.is_symlink() or not target.is_file() or hashlib.sha256(target.read_bytes()).hexdigest()!=digest:
   raise SystemExit('operation input changed: '+name)
 from coordinator_split_adapter import run
 run(globals(),sys.argv[1])
'''

if __name__=='__main__':
    raise SystemExit('Library renderer only; full fresh package/manifest review required')
