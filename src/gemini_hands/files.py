from __future__ import annotations

from pathlib import Path

from mcp.server.mcpserver.exceptions import ToolError

MAX_LINES = 800
MAX_BYTES = 46_080
MAX_FILE_BYTES = 100 * 1024 * 1024


def absolute_path(raw: str) -> Path:
    if not raw.startswith("/"):
        raise ToolError("Path must be an absolute path")
    return Path(raw)


def read_file(path: Path, start_line: int | None, end_line: int | None, byte_offset: int | None) -> str:
    if start_line is not None and start_line < 1:
        raise ToolError(f"invalid StartLine {start_line}: must be at least 1")
    if end_line is not None and end_line < 1:
        raise ToolError(f"invalid EndLine {end_line}: must be at least 1")
    if start_line and end_line and start_line > end_line:
        raise ToolError(f"invalid line range: StartLine {start_line} is greater than EndLine {end_line}")
    if byte_offset is not None and byte_offset < 0:
        raise ToolError(f"invalid ByteOffset {byte_offset}: must be non-negative")
    if not path.exists():
        raise ToolError("file does not exist")
    if path.is_dir():
        raise ToolError("path is a directory, not a file")
    if not path.is_file():
        raise ToolError("path is not a regular file")
    size = path.stat().st_size
    if size > MAX_FILE_BYTES:
        raise ToolError(f"cannot read {path}: file exceeds the 100 MB limit")
    data = path.read_bytes()
    if not data:
        return "File is empty"
    if b"\0" in data[:8192]:
        return f"Binary file, {len(data)} bytes. It was not inlined."
    text = data.decode("utf-8", errors="replace")
    lines = text.splitlines()
    start = (start_line or 1) - 1
    end = end_line if end_line is not None else len(lines)
    chosen = lines[start:end]
    limited = False
    if len(chosen) > MAX_LINES:
        chosen = chosen[:MAX_LINES]
        limited = True
    body = "\n".join(chosen)
    encoded = body.encode("utf-8")
    offset = byte_offset or 0
    if offset:
        encoded = encoded[offset:]
        body = encoded.decode("utf-8", errors="replace")
    truncated = False
    if len(body.encode("utf-8")) > MAX_BYTES:
        raw = body.encode("utf-8")[:MAX_BYTES]
        while raw and (raw[-1] & 0xC0) == 0x80:
            raw = raw[:-1]
        body = raw.decode("utf-8", errors="replace")
        truncated = True
    header = f"{len(chosen)} lines from {path}"
    if limited or truncated:
        header += ". Truncated; call read_file again with StartLine or ByteOffset to continue."
    return f"{header}\n{body}"


def write_file(path: Path, content: str, overwrite: bool, append: bool) -> str:
    if overwrite and append:
        raise ToolError("Overwrite and Append cannot both be true")
    path.parent.mkdir(parents=True, exist_ok=True)
    if path.exists() and not overwrite and not append:
        raise ToolError("file already exists. Set Overwrite or Append to true")
    mode = path.stat().st_mode if path.exists() else None
    if append and path.exists():
        existing = path.read_text(encoding="utf-8", errors="replace")
        if existing and not existing.endswith("\n"):
            existing += "\n"
        path.write_text(existing + content, encoding="utf-8")
    else:
        path.write_text(content, encoding="utf-8")
    if mode is not None:
        path.chmod(mode)
    return f"Wrote {path} ({path.stat().st_size} bytes)"


def edit_file(path: Path, target: str, replacement: str) -> str:
    if not target:
        raise ToolError("Target must not be empty")
    if not path.is_file():
        raise ToolError("file does not exist")
    original = path.read_text(encoding="utf-8", errors="replace")
    count = original.count(target)
    if count == 0:
        normalized = original.replace("\r\n", "\n")
        needle = target.replace("\r\n", "\n")
        count = normalized.count(needle)
        if count == 0:
            raise ToolError("target was not found in the file")
        updated = normalized.replace(needle, replacement.replace("\r\n", "\n"))
        if "\r\n" in original:
            updated = updated.replace("\n", "\r\n")
    else:
        updated = original.replace(target, replacement)
    path.write_text(updated, encoding="utf-8")
    return f"Replaced {count} occurrence(s) in {path}"
