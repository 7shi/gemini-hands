"""Refuse obviously destructive shell commands until the user confirms.

This is a guard against slips, not a security boundary. Anyone who can run
commands can also write a script that deletes files. The goal is to catch
the common forms (``rm -rf ~``, ``mkfs``, ``git reset --hard``) without
refusing everyday commands such as ``git add .``.
"""

from __future__ import annotations

import os
import shlex

from mcp.server.mcpserver.exceptions import ToolError

# Wrappers that run the next word as the real command.
_WRAPPERS = {"sudo", "doas", "env", "nohup", "time", "nice", "ionice", "command", "exec", "builtin", "xargs"}
_SHELLS = {"sh", "bash", "zsh", "dash", "ksh", "fish"}
_SEPARATORS = {";", "&&", "||", "|", "&", "|&", "(", ")", "\n"}
_POWER = {"shutdown", "reboot", "halt", "poweroff"}
_DISKUTIL_ERASE = {"erasedisk", "erasevolume", "zerodisk", "randomdisk", "secureerase", "partitiondisk", "reformat"}
_HOME_WORDS = {"~", "$HOME", "${HOME}"}
_MAX_DEPTH = 4


def refuse_destructive(command: str, confirm: bool) -> None:
    if confirm:
        return
    reason = destructive_reason(command)
    if reason:
        raise ToolError(
            f"Refused a destructive command ({reason}). Ask the user in the chat, then retry the same "
            f"command with Confirm set to true. Command: {command}"
        )


def destructive_reason(command: str, depth: int = 0) -> str | None:
    """Return a short reason when ``command`` looks destructive, else ``None``."""
    if depth > _MAX_DEPTH:
        return None
    for words in _segments(command):
        reason = _check(words, depth)
        if reason:
            return reason
    return None


def _segments(command: str) -> list[list[str]]:
    lexer = shlex.shlex(command.replace("\r", " "), posix=True, punctuation_chars=";&|()")
    lexer.whitespace_split = True
    lexer.commenters = ""
    try:
        tokens = list(lexer)
    except ValueError:
        tokens = command.split()
    segments: list[list[str]] = [[]]
    for token in tokens:
        if token in _SEPARATORS or (token and set(token) <= set(";&|()")):
            segments.append([])
            continue
        segments[-1].append(token)
    return [segment for segment in segments if segment]


def _check(words: list[str], depth: int) -> str | None:
    words = _strip_wrappers(words)
    if not words:
        return None
    name = os.path.basename(words[0])
    args = words[1:]

    if name in _SHELLS or name == "eval":
        inner = _inline_script(name, args)
        if inner is not None:
            return destructive_reason(inner, depth + 1)
        return None
    if name.startswith("mkfs") or name in {"wipefs", "fdisk", "sfdisk", "parted"}:
        return f"{name} rewrites disks"
    if name in _POWER:
        return f"{name} stops the machine"
    if name == "dd" and any(arg.startswith("of=") for arg in args):
        return "dd writes raw data"
    if name == "diskutil" and any(arg.lower() in _DISKUTIL_ERASE for arg in args):
        return "diskutil erases a disk"
    if name == "rm" and _has_flag(args, "r", "recursive") and _dangerous_targets(args):
        return "recursive rm on a top-level or home path"
    if name in {"chmod", "chown", "chgrp"} and _has_flag(args, "R", "recursive") and _dangerous_targets(args):
        return f"recursive {name} on a top-level or home path"
    if name == "find" and "-delete" in args and _dangerous_targets(_find_roots(args)):
        return "find -delete on a top-level or home path"
    if name == "git":
        return _git_reason(args)
    return None


def _strip_wrappers(words: list[str]) -> list[str]:
    index = 0
    while index < len(words):
        word = words[index]
        if "=" in word and not word.startswith("-") and word.split("=", 1)[0].isidentifier():
            index += 1  # FOO=bar command
            continue
        if os.path.basename(word) in _WRAPPERS:
            index += 1
            while index < len(words) and words[index].startswith("-"):
                index += 1  # sudo -u root, env -i, nice -n 5 (value is skipped below)
                if index < len(words) and words[index - 1] in {"-u", "-n", "-g", "-c"} and not words[index].startswith("-"):
                    index += 1
            continue
        break
    return words[index:]


def _inline_script(name: str, args: list[str]) -> str | None:
    if name == "eval":
        return " ".join(args) if args else None
    for index, arg in enumerate(args):
        if arg.startswith("-") and not arg.startswith("--") and "c" in arg[1:] and index + 1 < len(args):
            return args[index + 1]
    return None


def _has_flag(args: list[str], short: str, long: str) -> bool:
    for arg in args:
        if arg == "--":
            break
        if arg == f"--{long}":
            return True
        if arg.startswith("-") and not arg.startswith("--") and short.lower() in arg[1:].lower():
            return True
    return False


def _dangerous_targets(args: list[str]) -> bool:
    return any(_is_dangerous_path(arg) for arg in args if not arg.startswith("-") or arg == "-")


def _is_dangerous_path(raw: str) -> bool:
    text = raw.strip()
    if not text:
        return False
    while text.endswith("/") and len(text) > 1:
        text = text[:-1]
    if text in {"/", "*", ".", "..", "/*"} or text in _HOME_WORDS:
        return True
    while text.endswith("/*"):
        text = text[:-2] or "/"
    if text in {"/", "*", ".", ".."} or text in _HOME_WORDS:
        return True
    for home in _HOME_WORDS:
        if text.startswith(home + "/"):
            rest = text[len(home) + 1 :]
            if rest in {"", "*"}:
                return True
            norm = os.path.normpath(rest)
            return norm in {".", "..", "*"} or norm.startswith("../")
    if text.startswith("/"):
        parts = [part for part in os.path.normpath(text).split("/") if part]
        if len(parts) <= 1:
            return True  # /usr, /etc, /home, /Users
        return len(parts) == 2 and parts[0] in {"home", "Users"}  # someone's home directory
    return False


def _find_roots(args: list[str]) -> list[str]:
    roots: list[str] = []
    for arg in args:
        if arg.startswith("-") or arg in {"(", "!", ")"}:
            break
        roots.append(arg)
    return roots or ["."]


def _git_reason(args: list[str]) -> str | None:
    rest = list(args)
    while rest and rest[0].startswith("-"):
        rest = rest[2:] if rest[0] in {"-C", "-c", "--git-dir", "--work-tree", "--namespace"} else rest[1:]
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
