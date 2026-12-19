#!/usr/bin/env python3
"""Render a qualified successor, with an explicit bounded-rehearsal decision."""
import argparse
import ast
from contextlib import ExitStack
import fcntl
import hashlib
import json
import os
import posixpath
import re
import shlex
from pathlib import Path
import owned_group
from prepare_rehearsal import render
from artifact_retention import MAX_MANIFEST_BYTES, bounded_regular_file, require_entrypoint_report, write_report


_SHELL_NAMES = {'sh', 'bash', 'dash', 'ksh', 'zsh'}
# Their options and arguments can change which executable receives the next
# operand. Require direct literal commands rather than guessing that grammar.
_UNSUPPORTED_COMMAND_PREFIXES = {'env', 'command', 'builtin', 'time', 'timeout',
                                 'nohup', 'nice', 'setsid', 'stdbuf', 'sudo'}
# The literal scanner does not model compound-command grammar.
_UNSUPPORTED_SHELL_CONTROL_WORDS = {
    'if', 'then', 'elif', 'else', 'fi', 'case', 'in', 'esac',
    'for', 'select', 'while', 'until', 'do', 'done', 'function', 'coproc', '!', '{', '}',
}
_SHELL_SWITCH = re.compile(r'-[eu]*c[eu]*')
_SHELL_LITERAL_FLAGS = {'-e', '-u', '-eu', '-ue'}
_MAX_SHELL_NESTING = 4
# Standard trailing redirects remain supported. Do not guess at punctuation
# runs that could also include a shell command boundary.
_TRAILING_REDIRECTS = {'<', '>', '>>', '<>', '<&', '>&', '>|', '&>', '&>>', '<<', '<<-', '<<<'}


def _is_redirect_punctuation(token):
    return any(char in '<>' for char in token) and all(char in '();|&<>-' for char in token)


def _require_supported_redirection(token, following, command_position):
    if command_position and (_is_redirect_punctuation(token)
                             or token.isascii() and token.isdecimal() and _is_redirect_punctuation(following)):
        raise ValueError('unsupported leading successor shell redirection')
    if _is_redirect_punctuation(token) and token not in _TRAILING_REDIRECTS:
        raise ValueError('unsupported successor shell redirection punctuation')


def shell_command_index(argv, index, *, shell_text=False):
    """Find the command operand without interpreting positional arguments as options."""
    while index < len(argv):
        flag = argv[index]
        if flag is None:
            raise ValueError('successor shell invocation options must be literal')
        following = argv[index + 1] if index + 1 < len(argv) else ''
        if shell_text and (_is_redirect_punctuation(flag)
                           or flag.isascii() and flag.isdecimal() and _is_redirect_punctuation(following)):
            raise ValueError('unsupported successor shell redirection before command operand')
        if not flag.startswith(('-', '+')) or flag in {'-', '+', '--'}:
            return None
        if flag in _SHELL_LITERAL_FLAGS:
            pass
        elif flag == '-o' and following == 'pipefail':
            index += 1
        elif _SHELL_SWITCH.fullmatch(flag):
            # Bash consumes a `--` terminator before selecting the -c operand.
            operand = index + 2 if index + 1 < len(argv) and argv[index + 1] == '--' else index + 1
            if operand >= len(argv):
                raise ValueError('successor shell command operand missing')
            candidate = argv[operand]
            if operand == index + 1 and candidate is not None and candidate.startswith(('-', '+')):
                raise ValueError('unsupported successor shell options after command switch')
            return operand
        else:
            raise ValueError('unsupported successor shell invocation options')
        index += 1
    return None


_SHELL_LEXEME = re.compile(
    r'''[ \t]+|[();<>|&]+|(?:'[^']*'|"(?:[^"\\]|\\.)*"|\\.|[^ \t();<>|&'"\\])+'''
)


def _shell_boundary_provenance(value, tokens):
    """Classify raw punctuation only after matching the existing token stream."""
    raw = [match.group() for match in _SHELL_LEXEME.finditer(value)]
    if ''.join(raw) != value:
        raise ValueError('unsupported successor shell tokenization')
    words = [word for word in raw if not all(ch in ' \t' for ch in word)]
    # Keep shlex authoritative for decoding. Unmodeled or mismatched
    # tokenization must not turn a real shell separator into an argument.
    if len(words) != len(tokens):
        raise ValueError('unsupported successor shell tokenization')
    boundaries = []
    for raw_word, token in zip(words, tokens):
        is_operator = all(ch in '();<>|&' for ch in raw_word)
        if is_operator:
            if raw_word != token:
                raise ValueError('unsupported successor shell tokenization')
        elif shlex.split(raw_word) != [token]:
            raise ValueError('unsupported successor shell tokenization')
        boundaries.append(is_operator and all(ch in '();|&' for ch in raw_word))
    return boundaries


def shell_operands(value, depth=0):
    """Inspect bounded literal shell operands, never evaluate or execute text."""
    if depth > _MAX_SHELL_NESTING:
        raise ValueError('successor shell command nesting exceeds inspection limit')
    # shlex discards newlines rather than exposing shell command boundaries.
    # Only single-line literal shell text is inside this static grammar.
    if '\n' in value or '\r' in value:
        raise ValueError('successor shell command must be a single line')
    lexer = shlex.shlex(value, posix=True, punctuation_chars=True)
    lexer.whitespace_split = True
    lexer.commenters = ""
    tokens = list(lexer)
    boundaries = _shell_boundary_provenance(value, tokens)
    operands = []
    command_position = True
    i = 0
    while i < len(tokens):
        token = tokens[i]
        following = tokens[i + 1] if i + 1 < len(tokens) else ''
        _require_supported_redirection(token, following, command_position)
        operands.append(token)
        if boundaries[i]:
            command_position = True
        elif command_position and token.split('=', 1)[0].isidentifier() and '=' in token:
            pass  # A literal environment assignment precedes the command.
        elif command_position and token in _UNSUPPORTED_SHELL_CONTROL_WORDS:
            raise ValueError('unsupported successor shell control syntax')
        elif command_position and posixpath.basename(token) in _UNSUPPORTED_COMMAND_PREFIXES:
            raise ValueError('unsupported successor command prefix')
        elif command_position and token == 'exec':
            # A bare shell exec hands command position to its literal operand.
            # Do not interpret option-dependent wrapper grammars.
            if i + 1 < len(tokens) and tokens[i + 1].startswith('-'):
                raise ValueError('unsupported successor exec options')
        else:
            if command_position and posixpath.basename(token) in _SHELL_NAMES:
                script_index = shell_command_index(tokens, i + 1, shell_text=True)
                if script_index is not None:
                    operands.extend(shell_operands(tokens[script_index], depth + 1))
                    i = script_index
            command_position = False
        i += 1
    return operands


def references_root(text, root):
    # Owner-supplied manifests can include supported literal shell wrappers.
    # Retire those forms only after checking the exact package and operands;
    # a stricter grammar must still reject incomplete old-root replacement.
    # Inspect decoded Python literals rather than treating punctuation in
    # filenames (e.g. "/srv/slot:next") as a path separator.
    root = Path(posixpath.normpath('/' + str(root).lstrip('/')))
    tree = ast.parse(text)
    command_literals = set()
    for node in ast.walk(tree):
        if not isinstance(node, ast.Call):
            continue
        name = getattr(node.func, 'attr', getattr(node.func, 'id', None))
        if name in {'system', 'popen', 'run', 'Popen', 'call', 'check_call', 'check_output'}:
            arguments = node.args[:1] + [kw.value for kw in node.keywords if kw.arg in {'args', 'command', 'cmd'}]
            for arg in arguments:
                shell = next((kw.value for kw in node.keywords if kw.arg == "shell"), None)
                shell_text = (name in {"system", "popen"} or shell is not None
                              and not (isinstance(shell, ast.Constant) and shell.value is False)
                              or any(kw.arg is None for kw in node.keywords)
                              or len(node.args) >= 9)
                # With a shell, a sequence's first item is shell source,
                # not an executable name. Keep it outside the literal grammar.
                if shell_text and isinstance(arg, (ast.List, ast.Tuple)):
                    raise ValueError('unsupported successor shell argument sequence')
                if shell_text and isinstance(arg, (ast.JoinedStr, ast.BinOp)):
                    raise ValueError('successor shell command must not be dynamically formatted or computed')
                if shell_text and isinstance(arg, ast.Constant):
                    if isinstance(arg.value, bytes):
                        raise ValueError('successor shell command must be a text literal')
                    if isinstance(arg.value, str):
                        command_literals.add(arg)
                # Shell scripts supplied to an absolute executable in argv.
                if (isinstance(arg, (ast.Tuple, ast.List)) and arg.elts
                        and isinstance(arg.elts[0], ast.Constant)
                        and isinstance(arg.elts[0].value, str)):
                    executable = posixpath.basename(arg.elts[0].value)
                    if executable in _UNSUPPORTED_COMMAND_PREFIXES:
                        raise ValueError('unsupported successor command prefix')
                    if executable not in _SHELL_NAMES:
                        continue
                    argv = [value.value if isinstance(value, ast.Constant) and isinstance(value.value, str)
                            else None for value in arg.elts]
                    script_index = shell_command_index(argv, 1)
                    if script_index is not None:
                        script = arg.elts[script_index]
                        if not isinstance(script, ast.Constant) or not isinstance(script.value, str):
                            raise ValueError('successor shell command must not be dynamically formatted or computed')
                        command_literals.add(script)
    shell_tokens = {node: shell_operands(node.value) for node in command_literals}
    for node in ast.walk(tree):
        if not isinstance(node, ast.Constant) or not isinstance(node.value, (str, bytes)):
            continue
        value = node.value.decode('utf-8', 'surrogateescape') if isinstance(node.value, bytes) else node.value
        if node in shell_tokens:
            candidates = shell_tokens[node]
        elif value.startswith('/'):
            candidates = [value]
        else:
            # Some literals are complete shell command arguments.
            try:
                lexer = shlex.shlex(value, posix=True, punctuation_chars=True)
                lexer.whitespace_split = True
                lexer.commenters = ""
                candidates = list(lexer)
            except ValueError:
                continue
        for candidate in candidates:
            # Attached short-option absolute values need command-specific parsing.
            # Keep separate operands and explicit equals forms on the normal path.
            if re.match(r'^-[A-Za-z0-9]+/', candidate):
                raise ValueError('ambiguous attached absolute successor operand')
            if ('=' in candidate and (candidate.startswith('-') or
                    (not value.startswith('/') or node in command_literals)
                    and candidate.split('=', 1)[0].isidentifier())):
                _, candidate = candidate.split('=', 1)
            if candidate.startswith('/'):
                path = Path(posixpath.normpath('/' + candidate.lstrip('/')))
                if path == root or root in path.parents:
                    return True
    return False

def bind_successor_root(text, original, fresh):
    def canonical(value):
        return (isinstance(value, str)
                and re.fullmatch(r'/[A-Za-z0-9_.:-]+(?:/[A-Za-z0-9_.:-]+)*', value)
                and all(part not in {'.', '..'} for part in value.split('/')[1:])
                and posixpath.normpath(value) == value)
    if not canonical(original) or not canonical(fresh):
        raise ValueError("canonical root paths required")
    if original == fresh or fresh.startswith(original + '/') or original.startswith(fresh + '/'):
        raise ValueError("disjoint root paths required")
    if '\r' in text:
        raise ValueError("LF template required")
    tree = ast.parse(text)
    imports = [alias for node in tree.body
               if isinstance(node, ast.ImportFrom) and node.level == 0 and node.module == 'pathlib'
               for alias in node.names if alias.name == 'Path' and alias.asname is None]
    if len(imports) != 1:
        raise ValueError("one top-level pathlib.Path import required")
    bindings = [
        node for node in tree.body if isinstance(node, ast.Assign)
        and len(node.targets) == 1 and isinstance(node.targets[0], ast.Name)
        and node.targets[0].id == 'R'
    ]
    if len(bindings) != 1:
        raise ValueError("one top-level root literal required")
    binding = bindings[0]
    value = binding.value
    if (not isinstance(value, ast.Call) or not isinstance(value.func, ast.Name)
            or value.func.id != 'Path' or value.keywords or len(value.args) != 1
            or not isinstance(value.args[0], ast.Constant) or value.args[0].value != original):
        raise ValueError("manifest root must be a Path literal")
    literal = value.args[0]
    if ast.get_source_segment(text, literal) not in {repr(original), '"' + original + '"'}:
        raise ValueError("direct unescaped root literal required")
    for node in ast.walk(tree):
        kind = type(node).__name__
        if ((isinstance(node, ast.Name) and node.id in {'R', 'Path'} and isinstance(node.ctx, (ast.Store, ast.Del))
             and node is not binding.targets[0])
            or (isinstance(node, ast.arg) and node.arg in {'R', 'Path'})
            or (kind in {'FunctionDef', 'AsyncFunctionDef', 'ClassDef', 'ExceptHandler', 'MatchAs', 'MatchStar'}
                and getattr(node, 'name', None) in {'R', 'Path'})
            or (kind == 'MatchMapping' and getattr(node, 'rest', None) in {'R', 'Path'})
            or (isinstance(node, ast.alias) and (node.asname or node.name.split('.')[0]) in {'R', 'Path', '*'} and node is not imports[0])
            or (isinstance(node, (ast.Global, ast.Nonlocal)) and {'R', 'Path'}.intersection(node.names))):
            raise ValueError("template may not rebind its root or Path constructor")
        if (node is not literal and isinstance(node, ast.Constant)
                and ((isinstance(node.value, str) and original in node.value)
                     or (isinstance(node.value, bytes) and original.encode("utf-8") in node.value))):
            # Only a complete, canonical absolute pathname can disambiguate
            # a sibling component from an old-root reference. Keep refusing
            # ambiguous strings, shell text, and noncanonical paths here.
            sibling = (Path(node.value) if canonical(node.value)
                       and node.value.startswith(original)
                       and node.value.find(original, 1) == -1 else None)
            original_path = Path(original)
            if sibling is None or sibling == original_path or original_path in sibling.parents:
                raise ValueError("another literal contains the original root")
    # Python AST columns are UTF-8 byte offsets, not string indexes.
    lines = text.encode('utf-8').split(b'\n')
    i = literal.lineno - 1
    line = lines[i]
    lines[i] = line[:literal.col_offset] + repr(fresh).encode('ascii') + line[literal.end_col_offset:]
    return b'\n'.join(lines).decode('utf-8')


def prepare(base, operation_dir, rehearsal):
    base = Path(base).resolve()
    manifest = json.loads(bounded_regular_file(base/'manifest.json', MAX_MANIFEST_BYTES)[0])
    if not isinstance(manifest, dict):
        raise ValueError('invalid successor template manifest')
    source_revision = manifest.get('source')
    if not isinstance(source_revision, str) or not source_revision.strip():
        raise ValueError('explicit template source required')
    original_operation = manifest.get('original_operation')
    if (not isinstance(original_operation, str) or not original_operation.strip()
            or '\0' in original_operation or not posixpath.isabs(original_operation)):
        raise ValueError('explicit absolute original operation path required')
    hashes = manifest.get('sha256')
    required = {'image_layers.py', 'image-next-template.py', 'rollout-next-template.py'}
    if not isinstance(hashes, dict) or not required <= hashes.keys():
        raise ValueError('incomplete successor template manifest')
    files = {}
    for name, digest in hashes.items():
        if not re.fullmatch(r'[A-Za-z0-9_-][A-Za-z0-9_.-]*', name):
            raise ValueError('invalid package entry name')
        body, _ = bounded_regular_file(base/name, 1024 * 1024)
        if hashlib.sha256(body).hexdigest() != digest:
            raise ValueError('template changed: '+name)
        files[name] = body
    r = Path(operation_dir)
    if not r.is_absolute() or r.resolve() != r or not r.is_dir():
        raise ValueError('existing canonical operation directory required')
    policy = manifest['rehearsal_policy']
    rehearsed = render(rehearsal, policy, base, checked_manifest=manifest)
    if rehearsal['mode'] == 'bounded':
        # The renderer has already validated that this is a canonical root.
        root = Path(policy['root'])
        if r == root or root in r.parents:
            raise ValueError('operation directory must be outside the bounded rehearsal root')
    outputs = {'image_layers.py':files['image_layers.py'], 'rehearse.py':rehearsed.encode()}
    for target, source in [('image.py','image-next-template.py'), ('rollout.py','rollout-next-template.py')]:
        text = bind_successor_root(files[source].decode('utf-8-sig'), original_operation, str(r))
        # The literal binding is deliberately narrow, not a Python sandbox.
        # Retain the existing static operand checks for the reviewed source.
        if references_root(text, original_operation) or not references_root(text, str(r)):
            raise ValueError('operation root binding incomplete')
        outputs[target] = text.encode()
    for name, body in outputs.items():
        compile(body, name, 'exec')
    publish_outputs(r, outputs)
    return {'state':'prepared_only', 'template_source':source_revision,
            'rehearsal_mode':rehearsal['mode'],
            'outputs':{name:hashlib.sha256(body).hexdigest() for name,body in outputs.items()}}


def publish_outputs(directory, outputs):
    """Verify names at publication; callers need exclusive custody to preserve them."""
    with ExitStack() as opened:
        dir_fd = os.open(directory, os.O_RDONLY | os.O_DIRECTORY | os.O_NOFOLLOW)
        opened.callback(os.close, dir_fd)
        # Cooperating preparers cannot race publication or rollback, even
        # if their Path objects differ. Other writers are never overwritten.
        fcntl.flock(dir_fd, fcntl.LOCK_EX | fcntl.LOCK_NB)
        for name in outputs:
            try:
                os.stat(name, dir_fd=dir_fd, follow_symlinks=False)
            except FileNotFoundError:
                continue
            raise ValueError('output exists: ' + name)
        created = {}
        try:
            for name, body in outputs.items():
                # Let rollback see the newly created inode before Ctrl-C can unwind.
                with owned_group.deferred_interrupt():
                    fd = os.open(name, os.O_WRONLY | os.O_CREAT | os.O_EXCL | os.O_NOFOLLOW,
                                 0o600, dir_fd=dir_fd)
                    opened.callback(os.close, fd)
                    # Keep each opened inode pinned until publication or rollback.
                    created[name] = fd
                with os.fdopen(fd, 'wb', closefd=False) as out:
                    out.write(body)
                    out.flush()
                    os.fsync(fd)
            os.fsync(dir_fd)
            if not os.path.samestat(directory.lstat(), os.fstat(dir_fd)):
                raise RuntimeError('incomplete successor publication: directory was replaced')
            for name, fd in created.items():
                try:
                    current = os.stat(name, dir_fd=dir_fd, follow_symlinks=False)
                except FileNotFoundError as exc:
                    raise RuntimeError('incomplete successor publication: ' + name + ' disappeared') from exc
                if not os.path.samestat(current, os.fstat(fd)):
                    raise RuntimeError('incomplete successor publication: ' + name + ' was replaced')
        except BaseException as exc:
            failures = []
            for name, fd in reversed(list(created.items())):
                try:
                    current = os.stat(name, dir_fd=dir_fd, follow_symlinks=False)
                    if not os.path.samestat(current, os.fstat(fd)):
                        failures.append(name + ' was replaced')
                        continue
                    os.unlink(name, dir_fd=dir_fd)
                except FileNotFoundError:
                    continue
                except OSError:
                    failures.append(name)
            if created:
                try:
                    os.fsync(dir_fd)
                except OSError:
                    failures.append('directory sync')
            if failures:
                raise RuntimeError('incomplete successor rollback: ' + ', '.join(failures)) from exc
            raise


def main():
    p=argparse.ArgumentParser(description=__doc__)
    for name in ('operation-dir','rehearsal'):
        p.add_argument('--'+name, required=True, type=Path)
    a=p.parse_args()
    require_entrypoint_report()
    write_report(prepare(Path(__file__).resolve().parent, a.operation_dir,
                         json.loads(a.rehearsal.read_text())))

if __name__ == '__main__':
    main()
