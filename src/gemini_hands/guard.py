"""Refuse obviously destructive shell commands until the user confirms.

This guard is fail-closed for command syntax it cannot parse safely (unclosed
quotes, deep subshell nesting, huge brace expansions, etc.): unparseable
commands are refused until the caller retries with ``Confirm=true``.
"""

from __future__ import annotations

import os
import re
import shlex
from pathlib import Path

from mcp.server.mcpserver.exceptions import ToolError

from gemini_hands.config import config_dir

# Wrappers that execute the following word as the real command.
_WRAPPERS = {
    "sudo",
    "doas",
    "env",
    "nohup",
    "time",
    "nice",
    "ionice",
    "command",
    "exec",
    "builtin",
    "xargs",
    "timeout",
    "busybox",
    "stdbuf",
    "setsid",
    "chroot",
    "unshare",
    "strace",
    "ltrace",
    "caffeinate",
    "watch",
}
_WRAPPER_FLAG_ARGS: dict[str, set[str]] = {
    "sudo": {"-u", "-g", "-C", "-h", "-p", "-r", "-t", "-T", "-U"},
    "doas": {"-u", "-C"},
    "env": {"-u", "--unset", "-C", "--chdir", "-S", "--split-string"},
    "nice": {"-n", "--adjustment"},
    "ionice": {"-c", "-n", "-p", "-P", "-u"},
    "timeout": {"-k", "--kill-after", "-s", "--signal"},
    "stdbuf": {"-i", "--input", "-o", "--output", "-e", "--error"},
    "xargs": {"-I", "-n", "-P", "-L", "-d", "-E", "-a", "-s"},
    "watch": {"-n", "--interval"},
}
_WRAPPER_POSITIONALS: dict[str, int] = {
    "timeout": 1,  # timeout [opts] DURATION COMMAND ...
    "chroot": 1,  # chroot [opts] NEWROOT COMMAND ...
}
_SHELLS = {"sh", "bash", "zsh", "dash", "ksh", "fish"}
_PIPE_SEPARATORS = {"|", "|&"}
_CHAIN_SEPARATORS = {";", "&&", "||", "&", "(", ")", "\n"}
_ALL_SEPARATORS = _PIPE_SEPARATORS | _CHAIN_SEPARATORS
_POWER = {"shutdown", "reboot", "halt", "poweroff"}
_DISKUTIL_ERASE = {"erasedisk", "erasevolume", "zerodisk", "randomdisk", "secureerase", "partitiondisk", "reformat"}
_HOME_WORDS = {"~", "$HOME", "${HOME}"}
_KNOWN_PARAMS = {"HOME", "PWD", "OLDPWD"}
_PARAM_RE = re.compile(r"\$\{([A-Za-z_][A-Za-z0-9_]*)([^}]*)\}|\$([A-Za-z_][A-Za-z0-9_]*)")
_REDIR_PREFIX_RE = re.compile(r"^(?:\d*(?:<<<|<<|>>|<>|<|>)|&>>|&>)")
_REDIR_TOKEN_RE = re.compile(r"^(?:\d*(?:<<<|<<|>>|<>|<|>)|&>>|&>)$")
_SENSITIVE_HOME_REL = (
    # ~/.ssh stays here so the command guard still refuses named paths when the
    # sandbox is off. The OS sandbox allows reads of ~/.ssh and still denies
    # writes; that exception lives in sandbox.py, not in this list.
    ".ssh",
    ".gnupg",
    ".aws",
    ".kube",
    ".docker",
    ".gemini",
    ".azure",
    ".password-store",
    ".config/gh",
    ".config/gcloud",
    ".config/configstore",
    ".config/op",
    ".local/share/keyrings",
    ".netrc",
    ".git-credentials",
    ".pypirc",
    ".npmrc",
)
_GIT_EXEC_ENV = {
    "GIT_SSH_COMMAND",
    "GIT_EDITOR",
    "GIT_SEQUENCE_EDITOR",
    "GIT_PAGER",
    "GIT_EXTERNAL_DIFF",
}
_FIND_EXEC_FLAGS = {"-exec", "-execdir", "-ok", "-okdir"}
_FIND_DANGEROUS_CMDS = {"rm", "unlink", "shred", "chmod", "chown", "chgrp"}
_GIT_CMD_CONFIG_KEYS = {
    "core.sshcommand",
    "core.editor",
    "core.pager",
    "core.fsmonitor",
    "core.askpass",
    "sequence.editor",
    "diff.external",
    "gpg.program",
    "sendemail.sendmailcmd",
}
_GIT_CMD_CONFIG_SUFFIXES = (".cmd", ".clean", ".smudge", ".textconv")
_MAX_DEPTH = 4
_MAX_BRACE_EXPANSIONS = 64

_ANSI_SIMPLE = {
    "a": "\a",
    "b": "\b",
    "e": "\x1b",
    "E": "\x1b",
    "f": "\f",
    "n": "\n",
    "r": "\r",
    "t": "\t",
    "v": "\v",
    "\\": "\\",
    "'": "'",
    '"': '"',
    "?": "?",
}
_OCTAL_RE = re.compile(r"[0-7]{1,3}")
_HEX_RE = re.compile(r"[0-9a-fA-F]{1,2}")


class _ParseError(ValueError):
    pass


def refuse_destructive(command: str, confirm: bool, workspace: Path | str | None = None) -> None:
    if confirm:
        return
    reason = destructive_reason(command, workspace=workspace)
    if reason:
        raise ToolError(
            f"Refused a destructive command ({reason}). Ask the user in the chat, then retry the same "
            f"command with Confirm set to true. Command: {command}"
        )


def destructive_reason(command: str, depth: int = 0, workspace: Path | str | None = None) -> str | None:
    """Return a short reason when ``command`` looks destructive or cannot be parsed safely."""
    if depth > _MAX_DEPTH:
        return "command nesting too deep to inspect safely"
    base = Path(workspace).expanduser() if workspace is not None else None
    try:
        normalized = _expand_ansi_c_quotes(command)
        substitutions = _extract_substitutions(normalized)
        pipelines = _pipelines(normalized)
    except _ParseError as error:
        return f"command syntax could not be parsed safely ({error})"

    for inner in substitutions:
        reason = destructive_reason(inner, depth + 1, workspace=base)
        if reason:
            return reason

    try:
        for pipeline in pipelines:
            for stage_index, words in enumerate(pipeline):
                upstream = pipeline[:stage_index]
                reason = _check(words, depth, base, upstream=upstream)
                if reason:
                    return reason
    except _ParseError as error:
        return f"command syntax could not be parsed safely ({error})"
    return None


def _expand_ansi_c_quotes(command: str) -> str:
    """Decode bash/zsh ANSI-C ``$'...'`` quotes outside quotes into safe single-quoted text."""
    out: list[str] = []
    i = 0
    n = len(command)
    in_single = False
    in_double = False
    while i < n:
        ch = command[i]
        if in_single:
            out.append(ch)
            if ch == "'":
                in_single = False
            i += 1
            continue
        if in_double:
            if ch == "\\" and i + 1 < n:
                out.append(command[i : i + 2])
                i += 2
                continue
            out.append(ch)
            if ch == '"':
                in_double = False
            i += 1
            continue
        if ch == "\\" and i + 1 < n:
            out.append(command[i : i + 2])
            i += 2
            continue
        if ch == "'":
            in_single = True
            out.append(ch)
            i += 1
            continue
        if ch == '"':
            in_double = True
            out.append(ch)
            i += 1
            continue
        if ch == "$" and i + 1 < n and command[i + 1] == "'":
            decoded, end = _decode_ansi_c(command, i + 2)
            out.append(shlex.quote(decoded))
            i = end
            continue
        out.append(ch)
        i += 1
    if in_single or in_double:
        raise _ParseError("unclosed quote")
    return "".join(out)


def _decode_c_escapes(text: str) -> str:
    """Decode printf / echo -e backslash escapes so ``/\\n`` and ``\\x2f`` are visible."""
    decoded, _end = _decode_ansi_c(text, 0, stop_quote=False)
    return decoded


def _decode_ansi_c(text: str, start: int, *, stop_quote: bool = True) -> tuple[str, int]:
    chars: list[str] = []
    i = start
    n = len(text)
    while i < n:
        ch = text[i]
        if stop_quote and ch == "'":
            return "".join(chars), i + 1
        if ch == "\\":
            i += 1
            if i >= n:
                if stop_quote:
                    raise _ParseError("unterminated ANSI-C escape")
                chars.append("\\")
                break
            esc = text[i]
            if esc in _ANSI_SIMPLE:
                chars.append(_ANSI_SIMPLE[esc])
                i += 1
                continue
            if esc == "x":
                match = _HEX_RE.match(text, i + 1)
                if not match:
                    raise _ParseError("invalid hex escape in ANSI-C quote")
                chars.append(chr(int(match.group(0), 16)))
                i = match.end()
                continue
            if esc in {"u", "U"}:
                width = 4 if esc == "u" else 8
                hex_part = text[i + 1 : i + 1 + width]
                if not hex_part or not all(c in "0123456789abcdefABCDEF" for c in hex_part):
                    raise _ParseError("invalid unicode escape in ANSI-C quote")
                codepoint = int(hex_part, 16)
                if codepoint > 0x10FFFF:
                    raise _ParseError("unicode escape out of range")
                chars.append(chr(codepoint))
                i += 1 + len(hex_part)
                continue
            if "0" <= esc <= "7":
                match = _OCTAL_RE.match(text, i)
                assert match is not None
                chars.append(chr(int(match.group(0), 8) & 0xFF))
                i = match.end()
                continue
            if esc == "c" and i + 1 < n:
                chars.append(chr(ord(text[i + 1].upper()) ^ 0x40))
                i += 2
                continue
            chars.append("\\" + esc)
            i += 1
            continue
        chars.append(ch)
        i += 1
    if stop_quote:
        raise _ParseError("unterminated ANSI-C quote")
    return "".join(chars), n


def _extract_substitutions(command: str) -> list[str]:
    """Extract backtick `` `...` `` and ``$(...)`` subcommands outside single quotes."""
    found: list[str] = []
    i = 0
    n = len(command)
    in_single = False
    in_double = False
    while i < n:
        ch = command[i]
        if in_single:
            if ch == "'":
                in_single = False
            i += 1
            continue
        if ch == "\\" and i + 1 < n:
            i += 2
            continue
        if not in_double and ch == "'":
            in_single = True
            i += 1
            continue
        if ch == '"':
            in_double = not in_double
            i += 1
            continue
        if ch == "`":
            inner, end = _read_backtick(command, i + 1, in_double=in_double)
            found.append(inner)
            i = end
            continue
        if ch == "$" and i + 1 < n and command[i + 1] == "(":
            inner, end = _read_dollar_paren(command, i + 2)
            found.append(inner)
            i = end
            continue
        i += 1
    return found


def _read_backtick(text: str, start: int, *, in_double: bool) -> tuple[str, int]:
    buf: list[str] = []
    i = start
    n = len(text)
    while i < n:
        ch = text[i]
        if ch == "\\" and i + 1 < n:
            nxt = text[i + 1]
            if nxt in {"$", "`", "\\"} or (in_double and nxt == '"'):
                buf.append(nxt)
            else:
                buf.append(ch)
                buf.append(nxt)
            i += 2
            continue
        if ch == "`":
            return "".join(buf), i + 1
        buf.append(ch)
        i += 1
    raise _ParseError("unterminated backtick substitution")


def _read_dollar_paren(text: str, start: int) -> tuple[str, int]:
    i = start
    n = len(text)
    depth = 1
    in_single = False
    in_double = False
    while i < n:
        ch = text[i]
        if in_single:
            if ch == "'":
                in_single = False
            i += 1
            continue
        if ch == "\\" and i + 1 < n:
            i += 2
            continue
        if in_double:
            if ch == '"':
                in_double = False
            i += 1
            continue
        if ch == "'":
            in_single = True
            i += 1
            continue
        if ch == '"':
            in_double = True
            i += 1
            continue
        if ch == "(":
            depth += 1
        elif ch == ")":
            depth -= 1
            if depth == 0:
                return text[start:i], i + 1
        i += 1
    raise _ParseError("unterminated $(...) substitution")


def _pipelines(command: str) -> list[list[list[str]]]:
    """Tokenize ``command`` into chains of pipelines: ``[[stage1, stage2], ...]``."""
    lexer = shlex.shlex(command.replace("\r", "\n"), posix=True, punctuation_chars=";&|()\n")
    lexer.whitespace = " \t"
    lexer.whitespace_split = True
    lexer.commenters = ""
    try:
        tokens = list(lexer)
    except ValueError as error:
        raise _ParseError(str(error)) from error

    pipelines: list[list[list[str]]] = [[[]]]
    for token in tokens:
        if token in _PIPE_SEPARATORS:
            if pipelines[-1][-1]:
                pipelines[-1].append([])
            continue
        if token in _CHAIN_SEPARATORS or (token and set(token) <= set(";&|()\n")):
            if pipelines[-1][-1]:
                pipelines.append([[]])
            continue
        pipelines[-1][-1].append(token)
    cleaned: list[list[list[str]]] = []
    for pipeline in pipelines:
        stages = [stage for stage in pipeline if stage]
        if stages:
            cleaned.append(stages)
    return cleaned


def _check(
    words: list[str],
    depth: int,
    workspace: Path | None,
    *,
    upstream: list[list[str]] | None = None,
) -> str | None:
    words, extra_scripts, used_xargs, xargs_replace, assignments, xargs_from_file = _strip_wrappers(words)
    for script in extra_scripts:
        reason = destructive_reason(script, depth + 1, workspace=workspace)
        if reason:
            return reason
    env_reason = _git_env_reason(assignments, depth, workspace)
    if env_reason:
        return env_reason
    leading_redirs, words = _extract_leading_redirs(words)
    if leading_redirs:
        sensitive = _sensitive_words_reason(leading_redirs, workspace)
        if sensitive:
            return sensitive
    if not words:
        return _here_string_reason(leading_redirs, depth, workspace)

    # Expand command-name brace lists while preserving stripped wrappers/env state.
    cmd_variants = _expand_braces(words[0])
    if len(cmd_variants) > 1:
        for variant in cmd_variants:
            reason = _check_command(
                variant,
                [*words[1:], *leading_redirs],
                depth + 1,
                workspace,
                upstream=upstream,
                used_xargs=used_xargs,
                xargs_replace=xargs_replace,
                xargs_from_file=xargs_from_file,
            )
            if reason:
                return reason
        return None

    return _check_command(
        cmd_variants[0],
        [*words[1:], *leading_redirs],
        depth,
        workspace,
        upstream=upstream,
        used_xargs=used_xargs,
        xargs_replace=xargs_replace,
        xargs_from_file=xargs_from_file,
    )


def _check_command(
    raw_name: str,
    args: list[str],
    depth: int,
    workspace: Path | None,
    *,
    upstream: list[list[str]] | None = None,
    used_xargs: bool = False,
    xargs_replace: str | None = None,
    xargs_from_file: bool = False,
) -> str | None:
    if depth > _MAX_DEPTH:
        return "command nesting too deep to inspect safely"
    name = os.path.basename(raw_name)
    if name in {"export", "declare", "typeset", "local"}:
        exported: dict[str, str] = {}
        for arg in args:
            if "=" in arg and not arg.startswith("-") and arg.split("=", 1)[0].isidentifier():
                key, _, value = arg.partition("=")
                exported[key] = value
        reason = _git_env_reason(exported, depth, workspace)
        if reason:
            return reason
    if xargs_from_file and _xargs_file_is_risky(name, args):
        return "xargs reads targets from a file"
    if used_xargs and upstream:
        reason = _check_xargs_pipeline(name, args, xargs_replace, upstream, depth, workspace)
        if reason:
            return reason
    if name in _SHELLS or name == "eval":
        return _shell_reason(name, args, depth, workspace, upstream=upstream, used_xargs=used_xargs)

    reason = _command_reason(name, args, depth, workspace)
    if reason:
        return reason
    return _sensitive_words_reason([name, *args], workspace)


def _extract_leading_redirs(words: list[str]) -> tuple[list[str], list[str]]:
    """Separate redirections written before the command name (e.g. ``<<< 'cmd' sh -s``)."""
    redirs: list[str] = []
    index = 0
    while index < len(words):
        token = words[index]
        if _REDIR_TOKEN_RE.match(token):
            redirs.append(token)
            if index + 1 < len(words):
                redirs.append(words[index + 1])
                index += 2
            else:
                index += 1
            continue
        if _REDIR_PREFIX_RE.match(token):
            redirs.append(token)
            index += 1
            continue
        break
    return redirs, words[index:]


def _command_reason(name: str, args: list[str], depth: int, workspace: Path | None) -> str | None:
    if name.startswith("mkfs") or name in {"wipefs", "fdisk", "sfdisk", "parted"}:
        return f"{name} rewrites disks"
    if name in _POWER:
        return f"{name} stops the machine"
    if name == "dd" and any(arg.startswith("of=") for arg in args):
        return "dd writes raw data"
    if name == "diskutil" and any(arg.lower() in _DISKUTIL_ERASE for arg in args):
        return "diskutil erases a disk"
    if name == "rm" and _has_flag(args, "r", "recursive") and _dangerous_targets(args, workspace):
        return "recursive rm on a top-level or home path"
    if name in {"chmod", "chown", "chgrp"} and _has_flag(args, "R", "recursive") and _dangerous_targets(args, workspace):
        return f"recursive {name} on a top-level or home path"
    if name == "find":
        return _find_reason(args, depth, workspace)
    if name == "git":
        return _git_reason(args, depth, workspace)
    return None


def _check_xargs_pipeline(
    name: str,
    args: list[str],
    replace_str: str | None,
    upstream: list[list[str]],
    depth: int,
    workspace: Path | None,
) -> str | None:
    is_recursive_rm = name == "rm" and _has_flag(args, "r", "recursive")
    is_recursive_perm = name in {"chmod", "chown", "chgrp"} and _has_flag(args, "R", "recursive")
    is_plain_rm = name in _FIND_DANGEROUS_CMDS

    if not (is_recursive_rm or is_recursive_perm or is_plain_rm):
        return None

    # Inspect upstream pipeline producers.
    resolved_targets: list[str] = []
    has_dangerous_find = False
    opaque_upstream = False

    for stage in upstream:
        stripped, _extra, _ux, _xr, _assignments, _from_file = _strip_wrappers(stage)
        if not stripped:
            opaque_upstream = True
            continue
        producer = os.path.basename(stripped[0])
        pargs = stripped[1:]
        if producer in {"echo", "printf"}:
            decode_escapes = producer == "printf" or (
                producer == "echo" and any(arg == "-e" for arg in pargs)
            )
            start = 1 if producer == "printf" and pargs and "%" in pargs[0] else 0
            for raw_arg in pargs[start:]:
                if producer == "echo" and raw_arg in {"-n", "-e", "-E"}:
                    continue
                text = _decode_c_escapes(raw_arg) if decode_escapes else raw_arg
                for piece in re.split(r"[\s\x00]+", text):
                    if piece:
                        resolved_targets.append(piece)
        elif producer == "find":
            roots = _find_roots(pargs)
            resolved_targets.extend(roots)
            if _dangerous_targets(roots, workspace):
                has_dangerous_find = True
        else:
            opaque_upstream = True

    if is_plain_rm and has_dangerous_find:
        return f"piped find on a top-level or home path into xargs {name}"

    if is_recursive_rm or is_recursive_perm:
        if resolved_targets:
            substituted: list[str] = []
            if replace_str is not None:
                for target in resolved_targets:
                    substituted.extend(arg.replace(replace_str, target) for arg in args)
            else:
                substituted = [*args, *resolved_targets]
            if _dangerous_targets(substituted, workspace):
                return f"piped xargs {name} on a top-level or home path"
        if opaque_upstream:
            return f"piped xargs recursive {name} with dynamic stdin targets"
    return None


def _find_reason(args: list[str], depth: int, workspace: Path | None) -> str | None:
    roots = _find_roots(args)
    dangerous_root = _dangerous_targets(roots, workspace)
    if "-delete" in args and dangerous_root:
        return "find -delete on a top-level or home path"

    for subcmd in _find_exec_commands(args):
        stripped, _extra, _ux, _xr, _assignments, _from_file = _strip_wrappers(subcmd)
        if stripped:
            exec_name = os.path.basename(stripped[0])
            if dangerous_root and exec_name in _FIND_DANGEROUS_CMDS:
                return f"find -exec {exec_name} on a top-level or home path"
            if dangerous_root and exec_name in _SHELLS:
                return f"find -exec {exec_name} on a top-level or home path"
        # Substitute ``{}`` with each root and recursively check the exec command.
        if any("{}" in token for token in subcmd):
            for root in roots:
                concrete = [token.replace("{}", root) for token in subcmd]
                reason = _check(concrete, depth + 1, workspace)
                if reason:
                    return reason
        else:
            reason = _check(subcmd, depth + 1, workspace)
            if reason:
                return reason
    return None


def _find_exec_commands(args: list[str]) -> list[list[str]]:
    commands: list[list[str]] = []
    i = 0
    n = len(args)
    while i < n:
        if args[i] in _FIND_EXEC_FLAGS:
            i += 1
            sub: list[str] = []
            while i < n and args[i] not in {";", "+"}:
                sub.append(args[i])
                i += 1
            if sub:
                commands.append(sub)
        i += 1
    return commands


def _strip_wrappers(
    words: list[str],
) -> tuple[list[str], list[str], bool, str | None, dict[str, str], bool]:
    index = 0
    extra_scripts: list[str] = []
    used_xargs = False
    xargs_replace: str | None = None
    assignments: dict[str, str] = {}
    xargs_from_file = False
    while index < len(words):
        word = words[index]
        if "=" in word and not word.startswith("-") and word.split("=", 1)[0].isidentifier():
            key, _, value = word.partition("=")
            assignments[key] = value
            index += 1  # FOO=bar command
            continue
        wrapper = os.path.basename(word)
        if wrapper in _WRAPPERS:
            if wrapper == "xargs":
                used_xargs = True
            index += 1
            flag_args = _WRAPPER_FLAG_ARGS.get(wrapper, set())
            while index < len(words) and words[index].startswith("-"):
                flag = words[index]
                index += 1
                if flag == "--":
                    break
                if wrapper == "xargs" and flag == "--arg-file" and index < len(words):
                    xargs_from_file = True
                    index += 1
                    continue
                if wrapper == "xargs" and flag.startswith("--arg-file="):
                    xargs_from_file = True
                    continue
                if wrapper == "xargs" and flag.startswith("-I") and len(flag) > 2:
                    xargs_replace = flag[2:]
                    continue
                if wrapper == "xargs" and flag.startswith("--replace="):
                    xargs_replace = flag.split("=", 1)[1]
                    continue
                if wrapper == "xargs" and flag in {"-i", "--replace"}:
                    xargs_replace = "{}"
                    continue
                if wrapper == "env" and flag.startswith("--split-string="):
                    extra_scripts.append(flag.split("=", 1)[1])
                    continue
                if flag in flag_args and index < len(words):
                    if wrapper == "env" and flag in {"-S", "--split-string"}:
                        extra_scripts.append(words[index])
                    if wrapper == "xargs" and flag == "-I":
                        xargs_replace = words[index]
                    if wrapper == "xargs" and flag == "-a":
                        xargs_from_file = True
                    index += 1
            positionals = _WRAPPER_POSITIONALS.get(wrapper, 0)
            for _ in range(positionals):
                if index < len(words):
                    index += 1
            continue
        break
    return words[index:], extra_scripts, used_xargs, xargs_replace, assignments, xargs_from_file


def _inline_script(name: str, args: list[str]) -> str | None:
    script, _positionals = _split_shell_invocation(name, args)
    return script


def _split_shell_invocation(name: str, args: list[str]) -> tuple[str | None, list[str]]:
    """Return the inline script and the positional parameters after it."""
    if name == "eval":
        if not args:
            return None, []
        return " ".join(args), []
    for index, arg in enumerate(args):
        if arg.startswith("-") and not arg.startswith("--") and "c" in arg[1:] and index + 1 < len(args):
            return args[index + 1], args[index + 2 :]
    return None, []


def _shell_reason(
    name: str,
    args: list[str],
    depth: int,
    workspace: Path | None,
    *,
    upstream: list[list[str]] | None,
    used_xargs: bool = False,
) -> str | None:
    here = _here_string_reason(args, depth, workspace)
    if here:
        return here
    script, positionals = _split_shell_invocation(name, args)
    if upstream and (script is None or used_xargs):
        return "shell reads its script or arguments from a pipe"
    if script is None:
        return _sensitive_words_reason(args, workspace)
    # shlex splits ``$(`` into ``$`` and ``(``, so ``eval ... $(...)`` leaves a trailing ``$`` token.
    if (
        script == "$"
        or (name == "eval" and any(arg == "$" or arg.endswith("$") for arg in args))
        or _script_hides_substitution(script)
    ):
        return "shell script is built by command substitution"
    reason = destructive_reason(script, depth + 1, workspace=workspace)
    if reason:
        return reason
    if _script_uses_positionals(script):
        for arg in positionals:
            if _is_dangerous_path(arg, workspace) or _sensitive_words_reason([arg], workspace):
                return "shell positional parameter is a top-level, home, or sensitive path"
    return _sensitive_words_reason([script, *positionals], workspace)


def _here_string_reason(args: list[str], depth: int, workspace: Path | None) -> str | None:
    for index, arg in enumerate(args):
        body: str | None = None
        if arg == "<<<":
            body = args[index + 1] if index + 1 < len(args) else None
        elif arg.startswith("<<<"):
            body = arg[3:]
        if arg == "<<<" or arg.startswith("<<<"):
            if body is None or body == "":
                return "shell here-string could not be inspected safely"
            reason = destructive_reason(body, depth + 1, workspace=workspace)
            if reason:
                return reason
    return None


def _script_uses_positionals(script: str) -> bool:
    return re.search(r"\$\{?[0-9*@]", script) is not None


def _script_hides_substitution(script: str) -> bool:
    """True when the script still contains a command substitution after arithmetic is removed."""
    return "$(" in _strip_arithmetic(script) or "`" in script


def _strip_arithmetic(script: str) -> str:
    out: list[str] = []
    index = 0
    while index < len(script):
        if script.startswith("$((", index):
            end = _matching_paren(script, index + 2)
            if end is None:
                out.append(script[index])
                index += 1
                continue
            out.append("0")
            index = end
            continue
        out.append(script[index])
        index += 1
    return "".join(out)


def _matching_paren(text: str, open_index: int) -> int | None:
    """Return the index after the close paren that matches ``text[open_index]``."""
    depth = 0
    index = open_index
    while index < len(text):
        char = text[index]
        if char == "(":
            depth += 1
        elif char == ")":
            depth -= 1
            if depth == 0:
                return index + 1
        index += 1
    return None


def _xargs_file_is_risky(name: str, args: list[str]) -> bool:
    if name in _SHELLS or name == "eval" or name in _FIND_DANGEROUS_CMDS:
        return True
    return False


def _git_env_reason(assignments: dict[str, str], depth: int, workspace: Path | None) -> str | None:
    for name in _GIT_EXEC_ENV:
        if name not in assignments:
            continue
        reason = destructive_reason(assignments[name], depth + 1, workspace=workspace)
        if reason:
            return reason
    raw_count = assignments.get("GIT_CONFIG_COUNT", "")
    if not raw_count.isdigit():
        return None
    count = int(raw_count)
    if count > 64:
        return "git config environment is too large to inspect safely"
    for number in range(count):
        key = assignments.get(f"GIT_CONFIG_KEY_{number}", "")
        value = assignments.get(f"GIT_CONFIG_VALUE_{number}", "")
        reason = _git_config_reason(f"{key}={value}", depth, workspace)
        if reason:
            return reason
    return None


class _Unexpanded(Exception):
    pass


def _expand_known_params(text: str, workspace: Path | None) -> str | None:
    """Expand ``HOME`` and ``PWD`` operations. ``None`` means the result is not static."""
    if "$" not in text:
        return text

    def replace(match: re.Match[str]) -> str:
        name = match.group(1) or match.group(3)
        operation = match.group(2) if match.group(1) else ""
        if name not in _KNOWN_PARAMS:
            return match.group(0)
        if name == "OLDPWD":
            raise _Unexpanded()
        value = str(Path.home() if name == "HOME" else (workspace if workspace is not None else Path.home()))
        try:
            return _apply_param_op(value, operation)
        except ValueError as error:
            raise _Unexpanded() from error

    try:
        return _PARAM_RE.sub(replace, text)
    except _Unexpanded:
        return None


def _apply_param_op(value: str, operation: str) -> str:
    if operation == "":
        return value
    if operation.startswith(":-"):
        return value
    if operation.startswith("-"):
        return value
    if operation.startswith(":"):
        return _substring(value, operation)
    if operation.startswith("##"):
        return _remove_affix(value, operation[2:], prefix=True, longest=True)
    if operation.startswith("#"):
        return _remove_affix(value, operation[1:], prefix=True, longest=False)
    if operation.startswith("%%"):
        return _remove_affix(value, operation[2:], prefix=False, longest=True)
    if operation.startswith("%"):
        return _remove_affix(value, operation[1:], prefix=False, longest=False)
    raise ValueError(f"unsupported parameter operation {operation!r}")


def _substring(value: str, operation: str) -> str:
    body = operation[1:]
    if ":" in body:
        offset_text, length_text = body.split(":", 1)
    else:
        offset_text, length_text = body, None
    offset = _param_int(offset_text, default=0)
    if offset < 0:
        offset = max(0, len(value) + offset)
    if length_text is None or length_text.strip() == "":
        return value[offset:]
    length = _param_int(length_text, default=None)
    if length < 0:
        raise ValueError("negative substring length")
    return value[offset : offset + length]


def _param_int(text: str, default: int | None) -> int:
    stripped = text.strip()
    if stripped == "":
        if default is None:
            raise ValueError("missing integer")
        return default
    if re.fullmatch(r"[+-]?[0-9]+", stripped) is None:
        raise ValueError(f"not an integer: {stripped!r}")
    return int(stripped)


def _remove_affix(value: str, pattern: str, *, prefix: bool, longest: bool) -> str:
    if pattern == "":
        return value
    regex = re.compile(_glob_to_regex(pattern))
    if prefix:
        ends = [end for end in range(len(value) + 1) if regex.fullmatch(value[:end])]
        if not ends:
            return value
        end = max(ends) if longest else min(ends)
        return value[end:]
    starts = [start for start in range(len(value) + 1) if regex.fullmatch(value[start:])]
    if not starts:
        return value
    start = min(starts) if longest else max(starts)
    return value[:start]


def _glob_to_regex(pattern: str) -> str:
    parts: list[str] = []
    for char in pattern:
        if char == "*":
            parts.append(".*")
        elif char == "?":
            parts.append(".")
        else:
            parts.append(re.escape(char))
    return "".join(parts)


def is_sensitive_path(path: Path) -> bool:
    """True when ``path`` is a credential file or directory this process must not touch."""
    candidates = [Path(os.path.normpath(path))]
    try:
        candidates.append(path.resolve(strict=False))
    except (OSError, RuntimeError):
        pass
    roots = _sensitive_roots()
    for candidate in candidates:
        for root in roots:
            if candidate == root or _path_within(candidate, root):
                return True
    return False


def _sensitive_roots() -> list[Path]:
    home = Path.home()
    raw_roots = [config_dir(), *(home / rel for rel in _SENSITIVE_HOME_REL)]
    roots: list[Path] = []
    for raw in raw_roots:
        roots.append(Path(os.path.normpath(raw)))
        try:
            roots.append(raw.resolve(strict=False))
        except (OSError, RuntimeError):
            continue
    return roots


def _path_within(path: Path, parent: Path) -> bool:
    try:
        path.relative_to(parent)
    except ValueError:
        return False
    return True


def _sensitive_words_reason(words: list[str], workspace: Path | None) -> str | None:
    for word in words:
        try:
            variants = _expand_braces(word)
        except _ParseError:
            return "command syntax could not be parsed safely (brace expansion)"
        for variant in variants:
            pieces = [variant]
            stripped_redir = _REDIR_PREFIX_RE.sub("", variant)
            if stripped_redir and stripped_redir != variant:
                pieces.append(stripped_redir)
            if "=" in variant:
                pieces.append(variant.split("=", 1)[1])
            for piece in pieces:
                concrete = _as_concrete_path(piece, workspace)
                if concrete is not None and is_sensitive_path(concrete):
                    return "command touches a sensitive credential path"
    return None


def _as_concrete_path(text: str, workspace: Path | None) -> Path | None:
    expanded = _expand_known_params(text.strip(), workspace)
    if expanded is None or expanded == "" or expanded.startswith("-"):
        return None
    if expanded.startswith("~"):
        head, sep, rest = expanded.partition("/")
        if head == "~":
            base = Path.home()
        elif head == "~+":
            base = workspace if workspace is not None else Path.home()
        else:
            user_home = Path(os.path.expanduser(head))
            if str(user_home) == head:
                return None
            base = user_home
        target = base / rest if sep else base
        return Path(os.path.normpath(target))
    if expanded.startswith("/"):
        return Path(os.path.normpath(expanded))
    if expanded.startswith("$"):
        return None
    if "/" in expanded or expanded.startswith("."):
        base = workspace if workspace is not None else Path.home()
        return Path(os.path.normpath(base / expanded))
    return None


def _has_flag(args: list[str], short: str, long: str) -> bool:
    for raw_arg in args:
        if raw_arg == "--":
            break
        for arg in _expand_braces(raw_arg):
            if arg == f"--{long}":
                return True
            if arg.startswith("-") and not arg.startswith("--") and short.lower() in arg[1:].lower():
                return True
    return False


def _dangerous_targets(args: list[str], workspace: Path | None) -> bool:
    after_double_dash = False
    for raw_arg in args:
        if not after_double_dash and raw_arg == "--":
            after_double_dash = True
            continue
        if not after_double_dash and raw_arg.startswith("-") and raw_arg != "-":
            continue
        for expanded in _expand_braces(raw_arg):
            if _is_dangerous_path(expanded, workspace):
                return True
    return False


def _expand_braces(word: str) -> list[str]:
    """Expand bash/zsh comma brace expressions such as ``{~,/tmp}`` or ``/{etc,tmp}``."""
    results = _expand_braces_inner(word)
    if len(results) > _MAX_BRACE_EXPANSIONS:
        raise _ParseError("brace expansion too large to inspect safely")
    return results


def _expand_braces_inner(word: str) -> list[str]:
    n = len(word)
    i = 0
    while i < n:
        ch = word[i]
        if ch == "{" and (i == 0 or word[i - 1] != "$"):
            match = _split_brace_group(word, i)
            if match is not None:
                options, end = match
                prefix = word[:i]
                suffix = word[end:]
                expanded: list[str] = []
                for option in options:
                    for item in _expand_braces_inner(prefix + option + suffix):
                        expanded.append(item)
                        if len(expanded) > _MAX_BRACE_EXPANSIONS:
                            raise _ParseError("brace expansion too large to inspect safely")
                return expanded
        i += 1
    return [word]


def _split_brace_group(word: str, open_index: int) -> tuple[list[str], int] | None:
    depth = 0
    parts: list[str] = []
    start = open_index + 1
    has_comma = False
    for i in range(open_index, len(word)):
        ch = word[i]
        if ch == "{":
            depth += 1
        elif ch == "}":
            depth -= 1
            if depth == 0:
                if not has_comma:
                    return None
                parts.append(word[start:i])
                return parts, i + 1
        elif ch == "," and depth == 1:
            has_comma = True
            parts.append(word[start:i])
            start = i + 1
    return None


def _is_dangerous_path(raw: str, workspace: Path | None = None) -> bool:
    text = raw.strip()
    if not text:
        return False
    expanded = _expand_known_params(text, workspace)
    if expanded is None:
        return True
    text = expanded.strip()
    if not text:
        return False
    if _PARAM_RE.search(text):
        return True
    while text.endswith("/") and len(text) > 1:
        text = text[:-1]
    if text in {"/", "*", ".", "..", "/*"} or text in _HOME_WORDS:
        return True
    while text.endswith("/*"):
        text = text[:-2] or "/"
    if text in {"/", "*", ".", ".."} or text in _HOME_WORDS:
        return True

    # Handle tilde expansions: ~, ~user (e.g. ~root, ~opc), ~+, ~-.
    if text.startswith("~"):
        head, sep, rest = text.partition("/")
        if head == "~+":
            if not sep or rest in {"", "*"}:
                return True
            return _is_dangerous_path(rest, workspace)
        if head == "~-":
            if not sep or rest in {"", "*"}:
                return True
            norm_rest = os.path.normpath(rest)
            return norm_rest in {".", "..", "*"} or norm_rest.startswith("../")
        # ~ or ~<username>
        if not sep or rest in {"", "*"}:
            return True
        norm_rest = os.path.normpath(rest)
        return norm_rest in {".", "..", "*"} or norm_rest.startswith("../")

    for home in ("$HOME", "${HOME}"):
        if text.startswith(home + "/"):
            rest = text[len(home) + 1 :]
            if rest in {"", "*"}:
                return True
            norm = os.path.normpath(rest)
            return norm in {".", "..", "*"} or norm.startswith("../")

    if text.startswith("/"):
        return _is_dangerous_absolute(text)
    norm = os.path.normpath(text)
    if norm in {"/", ".", "..", "*"}:
        return True
    parts = norm.split("/")
    if all(part == ".." for part in parts):
        return True
    if norm.startswith("../"):
        base = workspace if workspace is not None else Path.home()
        resolved = os.path.normpath(os.path.join(str(base), norm))
        if _is_dangerous_absolute(resolved):
            return True
    return False


def _is_dangerous_absolute(path: str) -> bool:
    normalized = os.path.normpath(path)
    parts = [part for part in normalized.split("/") if part]
    if len(parts) <= 1:
        return True  # /, /usr, /etc, /home, /Users
    if len(parts) == 2 and parts[0] in {"home", "Users"}:
        return True  # someone's home directory
    return normalized == os.path.normpath(str(Path.home()))


def _find_roots(args: list[str]) -> list[str]:
    roots: list[str] = []
    for arg in args:
        if arg.startswith("-") or arg in {"(", "!", ")"}:
            break
        roots.append(arg)
    return roots or ["."]


def _git_reason(args: list[str], depth: int, workspace: Path | None) -> str | None:
    rest = list(args)
    while rest and rest[0].startswith("-"):
        flag = rest[0]
        if flag == "-c" and len(rest) >= 2:
            reason = _git_config_reason(rest[1], depth, workspace)
            if reason:
                return reason
            rest = rest[2:]
            continue
        if flag.startswith("-c") and len(flag) > 2:
            reason = _git_config_reason(flag[2:], depth, workspace)
            if reason:
                return reason
            rest = rest[1:]
            continue
        rest = rest[2:] if flag in {"-C", "--git-dir", "--work-tree", "--namespace"} else rest[1:]
    if not rest:
        return None
    sub, tail = rest[0], rest[1:]
    if sub == "reset" and "--hard" in tail:
        return "git reset --hard discards local changes"
    if sub == "clean" and any(arg.startswith("-") and not arg.startswith("--") and "f" in arg for arg in tail):
        return "git clean -f deletes untracked files"
    if sub == "clean" and "--force" in tail:
        return "git clean --force deletes untracked files"
    if sub == "push" and any(arg in {"-f", "--force"} or arg.startswith("--force=") for arg in tail):
        return "git push --force rewrites remote history"
    if sub == "push" and any(arg.startswith("+") for arg in tail):
        return "git push +ref rewrites remote history"
    return None


def _git_config_reason(pair: str, depth: int, workspace: Path | None) -> str | None:
    key, sep, value = pair.partition("=")
    if not sep:
        return None
    lowered_key = key.strip().lower()
    val = value.strip()
    if val.startswith("!"):
        return destructive_reason(val[1:], depth + 1, workspace=workspace)
    if lowered_key.startswith("alias."):
        return destructive_reason(f"git {val}", depth + 1, workspace=workspace)
    if (
        lowered_key in _GIT_CMD_CONFIG_KEYS
        or lowered_key.startswith("pager.")
        or lowered_key.endswith(_GIT_CMD_CONFIG_SUFFIXES)
    ):
        return destructive_reason(val, depth + 1, workspace=workspace)
    return None
