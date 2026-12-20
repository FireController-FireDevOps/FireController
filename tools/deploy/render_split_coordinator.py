"""Render only a fresh coordinator; never edit/adopt the reviewed live stage."""
import ast
import hashlib
from pathlib import Path
import posixpath
import re


def _mentions_binding(node, names):
    if isinstance(node, ast.Name) and isinstance(node.ctx, (ast.Store, ast.Del)):
        return node.id in names
    if isinstance(node, ast.arg):
        return node.arg in names
    if isinstance(node, (ast.FunctionDef, ast.AsyncFunctionDef, ast.ClassDef, ast.ExceptHandler)):
        return node.name in names
    if type(node).__name__ in {'MatchAs', 'MatchStar'}:
        return node.name in names
    if type(node).__name__ == 'MatchMapping':
        return node.rest in names
    if isinstance(node, ast.alias):
        return (node.asname or node.name.split('.')[0]) in names or node.name == '*'
    if isinstance(node, ast.Global):
        return any(name in names for name in node.names)
    return False


def _normalized_absolute_path(value):
    if isinstance(value, bytes):
        value = value.decode('latin1')
    return (posixpath.normpath('/' + value.lstrip('/'))
            if isinstance(value, str) and value.startswith('/') else None)


def _other_root_literal(node, root_literal, old_root, sibling_literals):
    if node is root_literal or not isinstance(node, ast.Constant):
        return False
    value = node.value
    if isinstance(value, bytes):
        value = value.decode('latin1')
    if not isinstance(value, str):
        return False
    normalized = _normalized_absolute_path(value)
    if normalized is not None:
        path = Path(normalized)
        original = Path(old_root)
        if path == original or original in path.parents:
            return True
    if old_root not in value:
        return False
    # Permit only a complete, unambiguous canonical sibling literal, not
    # arbitrary prose or a mixed string that might still use the old root.
    return node not in sibling_literals or not re.fullmatch(re.escape(old_root) + r'[a-z0-9-]+', value)


def _is_path_constructor(node):
    return isinstance(node, ast.Call) and isinstance(node.func, ast.Name) and node.func.id == 'Path'


def _is_string_literal(node):
    return isinstance(node, ast.Constant) and isinstance(node.value, str)


def _literal_path_expression(node, *, in_join=False):
    if isinstance(node, ast.BinOp) and isinstance(node.op, ast.Div):
        left = _literal_path_expression(node.left, in_join=True)
        if left is None and _is_string_literal(node.left):
            if isinstance(node.right, ast.BinOp) and isinstance(node.right.op, ast.Div):
                raise ValueError('unsupported coordinator literal Path join')
            if not _is_path_constructor(node.right):
                return None  # division of two strings is not a Path join
            return posixpath.join(node.left.value, _literal_path_expression(node.right, in_join=True))
        right = node.right.value if _is_string_literal(node.right) else None
        if left is None:
            return right if right is not None and right.startswith('/') else None
        if right is None:
            raise ValueError('unsupported coordinator literal Path join')
        return posixpath.join(left, right)
    if (
        isinstance(node, ast.Call)
        and isinstance(node.func, ast.Attribute)
        and node.func.attr == 'joinpath'
    ):
        left = _literal_path_expression(node.func.value, in_join=True)
        if left is None:
            if node.keywords:
                return None
            # An absolute operand discards an unknown receiver and prefix.
            # Only the final uninterrupted literal suffix proves a result.
            suffix = []
            for arg in node.args:
                if not _is_string_literal(arg):
                    suffix = []
                elif arg.value.startswith('/') or suffix:
                    suffix.append(arg.value)
            return posixpath.join(*suffix) if suffix else None
        if node.keywords or not all(_is_string_literal(arg) for arg in node.args):
            raise ValueError('unsupported coordinator literal Path join')
        return posixpath.join(left, *(arg.value for arg in node.args))
    if not _is_path_constructor(node):
        return None
    # Do not give a partial prefix credit when a constructor operand
    # composes a component outside the literal-only grammar.
    if any(isinstance(arg, ast.BinOp) and isinstance(arg.op, ast.Add) for arg in node.args):
        raise ValueError('unsupported coordinator literal Path join')
    nested = any(_is_path_constructor(arg) for arg in node.args)
    if not in_join and len(node.args) < 2 and not nested:
        return None
    if node.keywords or not all(
        _is_path_constructor(arg) or isinstance(arg, ast.Constant) and isinstance(arg.value, str)
        for arg in node.args
    ):
        if in_join or nested:
            raise ValueError('unsupported coordinator literal Path join')
        # A dynamic suffix cannot qualify a known retained-root prefix.
        # Preserve the prefix for both original- and fresh-root checks.
        prefix = []
        for arg in node.args:
            if not isinstance(arg, ast.Constant) or not isinstance(arg.value, str):
                break
            prefix.append(arg.value)
        return posixpath.join(*prefix) if prefix else None
    parts = [
        _literal_path_expression(arg, in_join=True) if _is_path_constructor(arg) else arg.value
        for arg in node.args
    ]
    return posixpath.join(*parts) if parts else ''


def _normalized_joined_literal_path(node):
    return _normalized_absolute_path(_literal_path_expression(node))


def _joined_literal_paths(node):
    yield _normalized_joined_literal_path(node)
    if (not _is_path_constructor(node) or node.keywords
            or any(_is_path_constructor(arg) for arg in node.args)):
        return
    parts = []
    mixed = False
    for arg in node.args:
        if not isinstance(arg, ast.Constant) or not isinstance(arg.value, str):
            if mixed and parts:
                yield _normalized_absolute_path(posixpath.join(*parts))
            parts = []
            mixed = True
        elif mixed:
            parts.append(arg.value)
    if mixed and parts:
        yield _normalized_absolute_path(posixpath.join(*parts))


def _at_or_below_root(normalized, root):
    return normalized is not None and (normalized == root or normalized.startswith(root + '/'))


def _literal_path_has_original_root(node, old_root):
    return any(_at_or_below_root(path, old_root) for path in _joined_literal_paths(node))


def _check_authored_root_paths(nodes):
    # This checks explicit uses of the owned R binding, not dynamic dataflow
    # through Python callbacks. Keep the accepted value forms closed.
    parents = {child: parent for parent in nodes for child in ast.iter_child_nodes(parent)}
    message = 'unsupported coordinator root-relative path form'

    def check_value(node):
        owner = parents.get(node)
        argument = node
        if isinstance(owner, ast.keyword):
            if owner.arg is None:
                raise ValueError(message)
            argument, owner = owner, parents.get(owner)
        if isinstance(owner, ast.Call):
            # A path may be an opaque value passed to a reviewed named callback.
            if (not isinstance(owner.func, ast.Name) or owner.func.id == 'Path'
                    or argument not in (*owner.args, *owner.keywords)):
                raise ValueError(message)
        elif isinstance(owner, ast.Tuple) and isinstance(parents.get(owner), ast.Return):
            return
        elif not isinstance(owner, ast.Return):
            raise ValueError(message)

    for root in nodes:
        if not isinstance(root, ast.Name) or root.id != 'R' or not isinstance(root.ctx, ast.Load):
            continue
        join = parents.get(root)
        if not isinstance(join, ast.BinOp):
            check_value(root)
            continue
        if join.left is not root or not isinstance(join.op, ast.Div):
            raise ValueError(message)
        component = join.right
        if _is_string_literal(component):
            parts = component.value.split('/')
            if any(part in {'', '.', '..'} or not re.fullmatch(r'[a-zA-Z0-9_.-]+', part) for part in parts):
                raise ValueError(message)
        elif not isinstance(component, ast.Name):
            raise ValueError(message)
        # A Name is accepted only by the existing typed single-use check.
        check_value(join)


def _authored_relative_component_edit(statements, nodes, lines):
    uses = [
        node.right for node in nodes
        if isinstance(node, ast.BinOp) and isinstance(node.op, ast.Div)
        and isinstance(node.left, ast.Name) and node.left.id == 'R'
        and isinstance(node.right, ast.Name)
    ]
    if not uses:
        return None
    if len(uses) != 1:
        raise ValueError('unsupported coordinator relative component')
    use = uses[0]
    name = use.id
    declarations = [
        stmt for stmt in statements
        if isinstance(stmt, ast.AnnAssign) and stmt.simple
        and isinstance(stmt.target, ast.Name) and stmt.target.id == name
    ]
    bindings = [node for node in nodes if _mentions_binding(node, {name})]
    loads = [
        node for node in nodes if isinstance(node, ast.Name)
        and isinstance(node.ctx, ast.Load) and node.id == name
    ]
    if len(declarations) != 1 or loads != uses:
        raise ValueError('unsupported coordinator relative component')
    declaration = declarations[0]
    if (bindings != [declaration.target] or declaration.lineno >= use.lineno
            or not isinstance(declaration.annotation, ast.Name) or declaration.annotation.id != 'str'
            or any(_mentions_binding(node, {'str'}) or
                   isinstance(node, ast.Nonlocal) and name in node.names for node in nodes)
            or not _is_string_literal(declaration.value)
            or not re.fullmatch(r'[a-zA-Z0-9_-]+', declaration.value.value)):
        raise ValueError('unsupported coordinator relative component')
    # AST columns count UTF-8 bytes, but prefix edits use string indices.
    line = lines[use.lineno - 1].encode('utf-8')
    offset = sum(map(len, lines[:use.lineno - 1]))
    start = offset + len(line[:use.col_offset].decode('utf-8'))
    end = offset + len(line[:use.end_col_offset].decode('utf-8'))
    return start, end, repr(declaration.value.value)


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
        if len(condition.ops) == 1 and isinstance(condition.ops[0], ast.Eq):
            left, right = condition.left, condition.comparators[0]
            if any(isinstance(name, ast.Name) and name.id == '__name__'
                   and isinstance(value, ast.Constant) and value.value == '__main__'
                   for name, value in ((left, right), (right, left))):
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
    nodes = [node for stmt in statements for node in ast.walk(stmt)]
    root_targets = [node for node in nodes if _mentions_binding(node, {'R'})]
    if (len(bindings) != 1 or len(executable) != 1 or len(root_targets) != 1 or
            root_targets[0] not in executable[0].targets or
            bindings[0][0] + 1 != executable[0].lineno or
            bindings[0][1]['root'] != old_root):
        raise ValueError('coordinator template must bind the exact original operation root')
    root_literal = executable[0].value.args[0]
    sibling_literals = set()
    for statement in statements:
        if not isinstance(statement, (ast.Assign, ast.AnnAssign)):
            continue
        value = statement.value
        if (isinstance(value, ast.Call) and isinstance(value.func, ast.Name)
                and value.func.id == 'Path' and len(value.args) == 1 and not value.keywords):
            value = value.args[0]
        if isinstance(value, ast.Constant):
            sibling_literals.add(value)
    if any(
        _at_or_below_root(_normalized_absolute_path(node.value), fresh_root)
        if isinstance(node, ast.Constant)
        else any(_at_or_below_root(path, fresh_root) for path in _joined_literal_paths(node))
        for node in nodes if node is not root_literal
    ):
        raise ValueError('fresh operation root matches a retained template reference')
    if any(
        _other_root_literal(node, root_literal, old_root, sibling_literals)
        or _literal_path_has_original_root(node, old_root)
        for node in nodes
    ):
        raise ValueError('coordinator template has another reference to the original operation root')
    if any(_mentions_binding(node, {'exec', 'globals', '__builtins__'}) for node in nodes):
        raise ValueError('coordinator template shadows split loader bootstrap names')
    line_number, match = bindings[0]
    offset = sum(map(len, lines[:line_number]))
    start, end = (offset + position for position in match.span('root'))
    # Preserve the exact reviewed operation functions apart from the single
    # proven relative literal substitution and the fresh root binding.
    edits = [(start, end, fresh_root)]
    _check_authored_root_paths(nodes)
    component_edit = _authored_relative_component_edit(statements, nodes, lines)
    if component_edit is not None:
        edits.append(component_edit)
    for start, end, value in sorted(edits, reverse=True):
        prefix = prefix[:start] + value + prefix[end:]
    loader = '''import hashlib, json, sys, types
if len(sys.argv)!=2 or sys.argv[1] not in ('--prepare-reviewed-image','--admit-reviewed-operation'):
 raise SystemExit('explicit split operation mode required')
R, SOURCE = (namespace[key] for key in ('R', 'SOURCE'))
review=json.loads((R/'execution-review.json').read_text())
manifest_bytes=(R/'execution-hashes.json').read_bytes()
hashes=json.loads(manifest_bytes)
if review['state']!='independently_reviewed' or review['source']!=SOURCE or review['hashes']!=hashes:
 raise SystemExit('exact independent execution review required')
if not {'coordinator_split_adapter.py','prepared_release.py','prepared_image_content.py','owned_group.py',
        'release/tools/deploy/artifact_retention.py','image.py','rollout.py',
        'canonical-proof.json','release/bin/fcd'} <= set(hashes):
 raise SystemExit('execution manifest is incomplete')
module_paths={'artifact_retention':'release/tools/deploy/artifact_retention.py',
              'prepared_release':'prepared_release.py',
              'prepared_image_content':'prepared_image_content.py',
              'owned_group':'owned_group.py',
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
adapter=sys.modules['coordinator_split_adapter']
operational=adapter.OperationalContext(root=namespace['R'],source=namespace['SOURCE'],
 release_lease=namespace['RELEASE_LEASE'],call=namespace['call'],preimage=namespace['preimage'],
 window=namespace['window'],prior_image=namespace.get('IMAGE'))
adapter.run(operational,sys.argv[1],manifest_bytes)
'''
    return prefix + '''if __name__=='__main__':
 # Loader state belongs to its own namespace, not the coordinator callbacks.
 exec(''' + repr(loader) + ", {'namespace': globals()})\n"

if __name__=='__main__':
    raise SystemExit('Library renderer only; full fresh package/manifest review required')
