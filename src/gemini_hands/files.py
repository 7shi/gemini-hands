from __future__ import annotations

import contextlib
import os
import stat
import tempfile
from pathlib import Path

from mcp.server.mcpserver.exceptions import ToolError

MAX_LINES = 800
MAX_BYTES = 46_080
MAX_FILE_BYTES = 100 * 1024 * 1024
MAX_IMAGE_BYTES = 5 * 1024 * 1024
_BOM = b"\xef\xbb\xbf"
_IMAGE_MIMES = {
    ".png": "image/png",
    ".jpg": "image/jpeg",
    ".jpeg": "image/jpeg",
    ".webp": "image/webp",
    ".gif": "image/gif",
}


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
    first_line = start + 1
    numbered = [f"{first_line + idx}: {line}" for idx, line in enumerate(chosen)]
    body = "\n".join(numbered)
    encoded = body.encode("utf-8")
    offset = byte_offset or 0
    if offset > 0:
        if offset > len(encoded):
            offset = len(encoded)
        encoded = encoded[offset:]
    truncated = False
    next_offset = 0
    if len(encoded) > MAX_BYTES:
        trimmed = _trim_utf8_bytes(encoded, MAX_BYTES)
        next_offset = offset + len(trimmed)
        body = trimmed.decode("utf-8", errors="replace")
        truncated = True
    elif offset > 0:
        body = encoded.decode("utf-8", errors="replace")
    if chosen:
        last_line = first_line + len(chosen) - 1
        header = f"Lines {first_line}-{last_line} of {len(lines)} from {path}"
    else:
        header = f"0 lines from {path} ({len(lines)} total)"
    next_line = first_line + len(chosen)
    if truncated and limited:
        header += (
            f". Truncated; call read_file again with ByteOffset {next_offset} "
            f"(or StartLine {next_line}) to continue."
        )
    elif truncated:
        header += f". Truncated; call read_file again with ByteOffset {next_offset} to continue."
    elif limited:
        header += f". Truncated; call read_file again with StartLine {next_line} to continue."
    return f"{header}\n{body}"


def read_image(path: Path) -> tuple[str, bytes] | None:
    """Return ``(mime_type, raw_bytes)`` if ``path`` is a supported image within size limits."""
    mime = _IMAGE_MIMES.get(path.suffix.lower())
    if mime is None:
        return None
    if not path.exists() or path.is_dir() or not path.is_file():
        return None
    size = path.stat().st_size
    if size <= 0 or size > MAX_IMAGE_BYTES:
        return None
    data = path.read_bytes()
    if not _matches_image_magic(mime, data):
        return None
    return mime, data


def _matches_image_magic(mime: str, data: bytes) -> bool:
    if mime == "image/png":
        return data.startswith(b"\x89PNG\r\n\x1a\n")
    if mime == "image/jpeg":
        return data.startswith(b"\xff\xd8\xff")
    if mime == "image/gif":
        return data.startswith((b"GIF87a", b"GIF89a"))
    if mime == "image/webp":
        return len(data) >= 12 and data[:4] == b"RIFF" and data[8:12] == b"WEBP"
    return False


def write_file(path: Path, content: str, overwrite: bool, append: bool) -> str:
    if overwrite and append:
        raise ToolError("Overwrite and Append cannot both be true")
    st = _ensure_regular_if_exists(path)
    if st is not None and not overwrite and not append:
        raise ToolError("file already exists. Set Overwrite or Append to true")
    path.parent.mkdir(parents=True, exist_ok=True)
    data = content.encode("utf-8")
    if append and st is not None:
        size = _append_regular(path, data)
        return f"Wrote {path} ({size} bytes)"
    atomic_write(path, data)
    return f"Wrote {path} ({path.stat().st_size} bytes)"


def edit_file(path: Path, target: str, replacement: str, replace_all: bool = False) -> str:
    if not target:
        raise ToolError("Target must not be empty")
    if _ensure_regular_if_exists(path) is None:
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
        if count > 1 and not replace_all:
            raise ToolError(
                f"target matched {count} times in {path}; include more surrounding context or set ReplaceAll to true"
            )
        updated = normalized.replace(needle, replacement.replace("\r\n", "\n"))
        if "\r\n" in original:
            updated = updated.replace("\n", "\r\n")
    else:
        if count > 1 and not replace_all:
            raise ToolError(
                f"target matched {count} times in {path}; include more surrounding context or set ReplaceAll to true"
            )
        updated = original.replace(target, replacement)
    atomic_write(path, bom + updated.encode("utf-8"))
    return f"Replaced {count} occurrence(s) in {path}"


def atomic_write(path: Path, data: bytes) -> None:
    """Write through a temporary file and rename, so a crash never leaves half a file.

    A symlink is followed: the file it points to is replaced, the link stays.
    Non-regular targets (directories, FIFOs, sockets, device nodes) are refused.
    """
    target = Path(os.path.realpath(path)) if path.is_symlink() else path
    st = _ensure_regular_if_exists(target)
    mode = st.st_mode & 0o7777 if st is not None else 0o666 & ~_UMASK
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


def _ensure_regular_if_exists(path: Path) -> os.stat_result | None:
    try:
        st = path.stat()
    except FileNotFoundError:
        return None
    if stat.S_ISDIR(st.st_mode):
        raise ToolError("path is a directory, not a file")
    if not stat.S_ISREG(st.st_mode):
        raise ToolError("path is not a regular file")
    return st


def _append_regular(path: Path, data: bytes) -> int:
    flags = os.O_RDWR | os.O_APPEND | getattr(os, "O_NONBLOCK", 0)
    fd = os.open(path, flags)
    try:
        fstat = os.fstat(fd)
        if not stat.S_ISREG(fstat.st_mode):
            raise ToolError("path is not a regular file")
        prefix = b""
        if fstat.st_size > 0 and os.pread(fd, 1, fstat.st_size - 1) != b"\n":
            prefix = b"\n"
        payload = prefix + data
        view = memoryview(payload)
        written = 0
        while written < len(payload):
            written += os.write(fd, view[written:])
        return os.fstat(fd).st_size
    finally:
        os.close(fd)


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
