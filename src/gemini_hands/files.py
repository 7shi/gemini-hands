from __future__ import annotations

import contextlib
import os
import tempfile
from pathlib import Path

from mcp.server.mcpserver.exceptions import ToolError

MAX_LINES = 800
MAX_BYTES = 46_080
MAX_FILE_BYTES = 100 * 1024 * 1024
_BOM = b"\xef\xbb\xbf"


def _read_umask() -> int:
    mask = os.umask(0o022)
    os.umask(mask)
    return mask


_UMASK = _read_umask()


def absolute_path(raw: str) -> Path:
    if not raw.startswith("/"):
        raise ToolError("Path must be an absolute path")
    return Path(os.path.normpath(raw))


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
    raw_body = body.encode("utf-8")
    if len(raw_body) > MAX_BYTES:
        raw = _trim_utf8_bytes(raw_body, MAX_BYTES)
        body = raw.decode("utf-8", errors="replace")
        truncated = True
    header = f"{len(chosen)} lines from {path}"
    if limited or truncated:
        header += ". Truncated; call read_file again with StartLine or ByteOffset to continue."
    return f"{header}\n{body}"


def write_file(path: Path, content: str, overwrite: bool, append: bool) -> str:
    if overwrite and append:
        raise ToolError("Overwrite and Append cannot both be true")
    if path.exists() and path.is_dir():
        raise ToolError("path is a directory, not a file")
    if path.exists() and not overwrite and not append:
        raise ToolError("file already exists. Set Overwrite or Append to true")
    path.parent.mkdir(parents=True, exist_ok=True)
    data = content.encode("utf-8")
    if append and path.exists():
        prefix = b""
        if path.stat().st_size:
            with path.open("rb") as handle:
                handle.seek(-1, os.SEEK_END)
                if handle.read(1) != b"\n":
                    prefix = b"\n"
        with path.open("ab") as handle:
            handle.write(prefix + data)
    else:
        atomic_write(path, data)
    return f"Wrote {path} ({path.stat().st_size} bytes)"


def edit_file(path: Path, target: str, replacement: str) -> str:
    if not target:
        raise ToolError("Target must not be empty")
    if not path.is_file():
        raise ToolError("file does not exist")
    raw = path.read_bytes()
    bom = _BOM if raw.startswith(_BOM) else b""
    original = _decode_strict(raw[len(bom):], path)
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
    atomic_write(path, bom + updated.encode("utf-8"))
    return f"Replaced {count} occurrence(s) in {path}"


def atomic_write(path: Path, data: bytes) -> None:
    """Write through a temporary file and rename, so a crash never leaves half a file.

    A symlink is followed: the file it points to is replaced, the link stays.
    """
    target = Path(os.path.realpath(path)) if path.is_symlink() else path
    mode = target.stat().st_mode & 0o7777 if target.exists() else 0o666 & ~_UMASK
    fd, temp = tempfile.mkstemp(prefix=f".{target.name}.", suffix=".tmp", dir=target.parent)
    try:
        with os.fdopen(fd, "wb") as handle:
            handle.write(data)
            handle.flush()
            os.fsync(handle.fileno())
        os.chmod(temp, mode)
        os.replace(temp, target)
    except BaseException:
        with contextlib.suppress(OSError):
            os.unlink(temp)
        raise


def _decode_strict(data: bytes, path: Path) -> str:
    try:
        return data.decode("utf-8")
    except UnicodeDecodeError as error:
        raise ToolError(
            f"{path} is not valid UTF-8 (bad byte at offset {error.start}). It was left unchanged so its "
            "encoding is not damaged. Convert it first (for example with iconv) or edit it with run_command."
        ) from error


def _trim_utf8_bytes(data: bytes, limit: int) -> bytes:
    """Slice UTF-8 bytes at ``limit`` without splitting a multi-byte character."""
    raw = data[:limit]
    i = len(raw)
    while i > 0 and (raw[i - 1] & 0xC0) == 0x80:
        i -= 1
    if i > 0:
        lead = raw[i - 1]
        if lead >= 0xC0:
            expected = 2 if lead < 0xE0 else 3 if lead < 0xF0 else 4
            if len(raw) - (i - 1) < expected:
                return raw[: i - 1]
    return raw
