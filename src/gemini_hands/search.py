from __future__ import annotations

import os
from collections.abc import Callable
from pathlib import Path

from mcp.server.mcpserver.exceptions import ToolError

SKIP_DIRS = {".git", "node_modules", ".venv", "__pycache__", "dist"}
MAX_LIST = 500
MAX_HITS = 100
MAX_GREP_FILE_BYTES = 10 * 1024 * 1024


def list_dir(path: Path, is_allowed: Callable[[Path], bool] | None = None) -> str:
    if not path.is_dir():
        raise ToolError("path is not a directory")
    names = [
        item
        for item in sorted(path.iterdir(), key=lambda item: item.name)
        if is_allowed is None or is_allowed(item)
    ]
    lines = []
    for item in names[:MAX_LIST]:
        suffix = "/" if item.is_dir() else ""
        lines.append(item.name + suffix)
    extra = ""
    if len(names) > MAX_LIST:
        extra = f"\n... {len(names) - MAX_LIST} more entries omitted"
    return f"{len(names)} entries in {path}\n" + "\n".join(lines) + extra


def grep_search(
    path: Path,
    query: str,
    case_insensitive: bool,
    is_regex: bool,
    is_allowed: Callable[[Path], bool] | None = None,
) -> str:
    if not query:
        raise ToolError("Query must not be empty")
    import re

    flags = re.IGNORECASE if case_insensitive else 0
    try:
        pattern = re.compile(query if is_regex else re.escape(query), flags)
    except re.error as error:
        raise ToolError(f"invalid regular expression: {error}") from error
    hits: list[str] = []
    for file_path in _files(path, is_allowed=is_allowed):
        try:
            if file_path.stat().st_size > MAX_GREP_FILE_BYTES:
                continue
            with file_path.open("rb") as handle:
                head = handle.read(2048)
                if b"\0" in head:
                    continue
                raw = head + handle.read()
        except OSError:
            continue
        text = raw.decode("utf-8", errors="replace")
        for number, line in enumerate(text.splitlines(), start=1):
            if pattern.search(line):
                hits.append(f"{file_path}:{number}:{line[:240]}")
                if len(hits) >= MAX_HITS:
                    return f"{len(hits)} matches, search stopped early\n" + "\n".join(hits)
    if not hits:
        return "No matches"
    return f"{len(hits)} matches\n" + "\n".join(hits)


def find_by_name(
    path: Path,
    pattern: str,
    is_allowed: Callable[[Path], bool] | None = None,
) -> str:
    if not pattern:
        raise ToolError("Pattern must not be empty")
    from fnmatch import fnmatch

    found: list[str] = []
    for file_path in _files(path, include_dirs=True, is_allowed=is_allowed):
        if fnmatch(file_path.name, pattern):
            found.append(str(file_path))
            if len(found) >= MAX_HITS:
                break
    if not found:
        return "No matches"
    note = " search stopped early" if len(found) >= MAX_HITS else ""
    return f"{len(found)} matches{note}\n" + "\n".join(found)


def _files(
    path: Path,
    include_dirs: bool = False,
    is_allowed: Callable[[Path], bool] | None = None,
):
    if path.is_file():
        if is_allowed is None or is_allowed(path):
            yield path
        return
    if not path.is_dir():
        raise ToolError("path does not exist")
    for dirpath, dirnames, filenames in os.walk(path):
        current = Path(dirpath)
        dirnames[:] = [
            name
            for name in dirnames
            if name not in SKIP_DIRS and (is_allowed is None or is_allowed(current / name))
        ]
        if include_dirs:
            for name in dirnames:
                yield current / name
        for name in filenames:
            candidate = current / name
            if is_allowed is None or is_allowed(candidate):
                yield candidate
