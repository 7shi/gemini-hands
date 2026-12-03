"""Compact workspace index for MCP initialize instructions.

Scans only ``<workspace>/AGENTS.md``, ``<workspace>/CLAUDE.md``, and
``<workspace>/.agents/skills/*/SKILL.md``. Frontmatter ``name`` and
``description`` are sanitized because skill files are untrusted. File bodies
are never copied into the index; the model can ``read_file`` them later.

The scan runs when instructions are built and again from ``list_skills`` when
a ``SKILL.md`` or convention file changes. Other tool calls do not walk the
directory.
"""

from __future__ import annotations

import json
import os
import re
import stat
import unicodedata
from collections.abc import Callable
from dataclasses import dataclass
from pathlib import Path

from mcp.server.mcpserver.exceptions import ToolError

MAX_SKILLS = 200
INSTRUCTION_BUDGET = 8192
MAX_SKILLS_JSON_BYTES = 56 * 1024
NAME_LIMIT = 64
DESCRIPTION_LIMIT = 160
_FRONTMATTER_BYTES = 8192
_NO_DESCRIPTION = "(no description)"
_ANSI = re.compile(r"\x1b\[[0-?]*[ -/]*[@-~]")

Allow = Callable[[Path], Path]


@dataclass(frozen=True)
class Convention:
    name: str
    path: str


@dataclass(frozen=True)
class Skill:
    name: str
    description: str
    path: str


@dataclass(frozen=True)
class CapabilityIndex:
    workspace: str
    conventions: tuple[Convention, ...]
    skills: tuple[Skill, ...]
    omitted: int
    stamp: tuple

    def to_json(self) -> str:
        """Encode the index, moving a trailing run of skills into ``omitted`` to stay within 56 KB."""
        return self.json_within(MAX_SKILLS_JSON_BYTES)

    def json_within(self, limit: int) -> str:
        out = _encode_index(self)
        if len(out.encode("utf-8")) <= limit or not self.skills:
            return out
        lo, hi = 0, len(self.skills)
        best = ""
        while lo <= hi:
            mid = lo + (hi - lo) // 2
            trimmed = CapabilityIndex(
                workspace=self.workspace,
                conventions=self.conventions,
                skills=self.skills[:mid],
                omitted=self.omitted + (len(self.skills) - mid),
                stamp=self.stamp,
            )
            cand = _encode_index(trimmed)
            if len(cand.encode("utf-8")) <= limit:
                best = cand
                lo = mid + 1
            else:
                hi = mid - 1
        if best:
            return best
        trimmed = CapabilityIndex(
            workspace=self.workspace,
            conventions=self.conventions,
            skills=(),
            omitted=self.omitted + len(self.skills),
            stamp=self.stamp,
        )
        return _encode_index(trimmed)


def stamp(workspace: Path, allow: Allow) -> tuple:
    """Cheap change token: mtimes and sizes, not file bodies."""
    root = Path(workspace)
    skills_dir = root / ".agents" / "skills"
    allowed = _try_allow(allow, skills_dir)
    children: list[tuple] = []
    if allowed is not None and allowed.is_dir():
        try:
            names = sorted(os.listdir(allowed))
        except OSError:
            names = []
        for name in names:
            children.append((name, _sig(allowed / name / "SKILL.md")))
    return (
        _sig(root / "AGENTS.md"),
        _sig(root / "CLAUDE.md"),
        _sig(skills_dir),
        tuple(children),
    )


def scan(workspace: Path, allow: Allow) -> CapabilityIndex:
    """Build the index. Paths that fail ``allow`` (the workspace guard) are skipped."""
    root = Path(workspace)
    conventions: list[Convention] = []
    for name in ("AGENTS.md", "CLAUDE.md"):
        found = _convention(root / name, name, allow)
        if found is not None:
            conventions.append(found)

    skills, omitted = _skills(root, allow)
    return CapabilityIndex(
        workspace=str(root),
        conventions=tuple(conventions),
        skills=tuple(skills),
        omitted=omitted,
        stamp=stamp(root, allow),
    )


def render_instructions(
    static: str,
    workspace: Path | str,
    index: CapabilityIndex,
    *,
    budget: int = INSTRUCTION_BUDGET,
) -> str:
    """Append the index to ``static``, keeping the root and conventions ahead of skills.

    ``budget`` is a UTF-8 byte cap for the whole instructions string. Skill lines
    that do not fit are replaced by one overflow line. The root and convention
    lines are kept even when the static guide already uses most of the budget.
    """
    chunks = [static, f"Workspace root: {workspace}\n"]
    if index.conventions:
        chunks.append("\n")
        for item in index.conventions:
            chunks.append(
                f"{item.name}: {item.path} — project convention; read this file before acting.\n"
            )
    base = "".join(chunks)
    if not index.skills and not index.omitted:
        return base

    header = "\nSkills:\n"
    lines = [f"{item.name} — {item.description} — {item.path}\n" for item in index.skills]
    prefix = base + header

    def fits(text: str) -> bool:
        return len(text.encode("utf-8")) <= budget

    shown: list[str] = []
    for index_in_list, line in enumerate(lines):
        rest = len(lines) - index_in_list - 1 + index.omitted
        tail = _overflow(rest) if rest else ""
        if fits(prefix + "".join(shown) + line + tail):
            shown.append(line)
            continue
        note = _overflow(len(lines) - index_in_list + index.omitted)
        if fits(prefix + "".join(shown) + note):
            return prefix + "".join(shown) + note
        if fits(base + "".join(shown) + note):
            return base + "".join(shown) + note
        if fits(base + note):
            return base + note
        return base
    if index.omitted:
        note = _overflow(index.omitted)
        if fits(prefix + "".join(shown) + note):
            return prefix + "".join(shown) + note
        if fits(base + "".join(shown) + note):
            return base + "".join(shown) + note
        if fits(base + note):
            return base + note
        return base
    return prefix + "".join(shown)


def _encode_index(index: CapabilityIndex) -> str:
    payload = {
        "workspace": index.workspace,
        "conventions": [{"name": item.name, "path": item.path} for item in index.conventions],
        "skills": [
            {"name": item.name, "description": item.description, "path": item.path}
            for item in index.skills
        ],
        "omitted": index.omitted,
    }
    return json.dumps(payload, ensure_ascii=False, separators=(",", ":"))


def sanitize_field(text: str, limit: int) -> str:
    """Collapse untrusted frontmatter to one short line."""
    text = _ANSI.sub("", text)
    cleaned: list[str] = []
    for char in text:
        if char in "\n\r\t":
            cleaned.append(" ")
            continue
        if char in "—–":
            cleaned.append("-")
            continue
        if unicodedata.category(char).startswith("C"):
            continue
        cleaned.append(char)
    collapsed = " ".join("".join(cleaned).split())
    if len(collapsed) <= limit:
        return collapsed
    return collapsed[: limit - 1].rstrip() + "…"


def _overflow(count: int) -> str:
    return f"… and {count} more skills, call list_skills\n"


def _convention(path: Path, name: str, allow: Allow) -> Convention | None:
    allowed = _try_allow(allow, path)
    if allowed is None or not _is_regular(allowed):
        return None
    shown = str(allowed)
    if not _single_line(shown):
        return None
    return Convention(name, shown)


def _skills(root: Path, allow: Allow) -> tuple[list[Skill], int]:
    skills_dir = root / ".agents" / "skills"
    allowed_dir = _try_allow(allow, skills_dir)
    if allowed_dir is None or not allowed_dir.is_dir():
        return [], 0
    try:
        names = sorted(os.listdir(allowed_dir))
    except OSError:
        return [], 0

    found: list[Skill] = []
    for name in names:
        child = _try_allow(allow, allowed_dir / name)
        if child is None or not child.is_dir():
            continue
        skill_path = _try_allow(allow, child / "SKILL.md")
        if skill_path is None or not _is_regular(skill_path):
            continue
        shown = str(skill_path)
        if not _single_line(shown):
            continue
        text = _read_head(skill_path)
        meta = parse_frontmatter(text) if text is not None else None
        raw_name = ""
        raw_description = ""
        if meta is not None:
            raw_name = meta.get("name", "")
            raw_description = meta.get("description", "")
        skill_name = sanitize_field(raw_name, NAME_LIMIT) or sanitize_field(name, NAME_LIMIT)
        if not skill_name or not _single_line(skill_name):
            continue
        description = sanitize_field(raw_description, DESCRIPTION_LIMIT) or _NO_DESCRIPTION
        found.append(Skill(skill_name, description, shown))

    found.sort(key=lambda item: item.name)
    omitted = max(0, len(found) - MAX_SKILLS)
    return found[:MAX_SKILLS], omitted


def parse_frontmatter(text: str) -> dict[str, str] | None:
    """Parse a small YAML subset: ``key: value`` plus ``>`` / ``|`` blocks."""
    if text.startswith("\ufeff"):
        text = text[1:]
    lines = text.splitlines()
    if not lines or lines[0].strip() != "---":
        return None
    data: dict[str, str] = {}
    index = 1
    while index < len(lines):
        line = lines[index]
        if line.strip() == "---":
            return data
        if not line.strip() or line.lstrip().startswith("#") or line[0] in " \t" or ":" not in line:
            index += 1
            continue
        key, _, raw = line.partition(":")
        key = key.strip()
        value, index = _take_value(lines, index, raw.strip())
        if key and key not in data:
            data[key] = value
    return None


def _take_value(lines: list[str], index: int, raw: str) -> tuple[str, int]:
    if raw in {">", ">-", ">+", "|", "|-", "|+"}:
        return _block(lines, index + 1)
    if raw == "" and index + 1 < len(lines) and lines[index + 1][:1] in " \t":
        return _block(lines, index + 1)
    return _unquote(raw), index + 1


def _block(lines: list[str], index: int) -> tuple[str, int]:
    parts: list[str] = []
    while index < len(lines):
        line = lines[index]
        if line.strip() == "---":
            break
        if line.strip() and line[0] not in " \t":
            break
        parts.append(line.strip())
        index += 1
    return " ".join(part for part in parts if part), index


def _unquote(raw: str) -> str:
    raw = raw.strip()
    if not raw:
        return ""
    if raw[0] in {'"', "'"}:
        quote = raw[0]
        out: list[str] = []
        escaped = False
        for char in raw[1:]:
            if escaped:
                if quote == '"' and char in {"n", "t"}:
                    out.append(" ")
                elif char in {quote, "\\"}:
                    out.append(char)
                else:
                    out.append(char)
                escaped = False
                continue
            if char == "\\" and quote == '"':
                escaped = True
                continue
            if char == quote:
                return "".join(out)
            out.append(char)
        return "".join(out)
    if " #" in raw:
        raw = raw.split(" #", 1)[0].rstrip()
    return raw


def _try_allow(allow: Allow, path: Path) -> Path | None:
    try:
        return allow(path)
    except (ToolError, OSError, ValueError):
        return None


def _is_regular(path: Path) -> bool:
    try:
        return path.is_file()
    except OSError:
        return False


def _read_head(path: Path) -> str | None:
    try:
        with path.open("rb") as handle:
            data = handle.read(_FRONTMATTER_BYTES)
    except OSError:
        return None
    return data.decode("utf-8", errors="replace")


def _single_line(text: str) -> bool:
    return "\n" not in text and "\r" not in text and "\x00" not in text


def _sig(path: Path) -> tuple:
    try:
        info = path.lstat()
    except OSError:
        return (None,)
    followed: tuple | None = None
    if stat.S_ISLNK(info.st_mode):
        try:
            target = path.stat()
            followed = (target.st_mtime_ns, target.st_size)
        except OSError:
            followed = None
    return (stat.S_IFMT(info.st_mode), info.st_mtime_ns, info.st_size, followed)
