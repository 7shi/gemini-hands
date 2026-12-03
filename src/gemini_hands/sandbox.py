"""OS sandbox for ``run_command``, matching the Go native server.

Linux uses bubblewrap (``bwrap``) when a short probe succeeds. macOS uses
Seatbelt (``sandbox-exec``) when that binary is executable. Otherwise, and when
``GEMINI_HANDS_NO_SANDBOX=1`` is set, sandboxing is ``none`` and the existing
Confirm / Refuse guard stays in force.

The bubblewrap profile is intentionally the same shape as the Go server:
``--ro-bind / /`` (the disk stays readable), no ``--unshare-net`` (the network
stays open), a private ``/tmp``, and a writable bind of the workspace. Writes
outside that workspace fail with a read-only filesystem error. Sensitive
credential roots other than ``~/.ssh``, and the audit log, are masked.
``~/.ssh`` stays readable so SSH Host aliases and private keys work, and
writes to it are still denied. The model can read SSH private keys.
"""

from __future__ import annotations

import os
import shutil
import subprocess
import sys
import tempfile
import threading
from pathlib import Path

from gemini_hands.guard import _sensitive_roots

SANDBOX_EXEC = "/usr/bin/sandbox-exec"

_probe_lock = threading.Lock()
_bwrap_probed = False
_bwrap_bin = ""


def clear_probe_cache() -> None:
    """Forget the cached bwrap probe. Tests use this."""
    global _bwrap_probed, _bwrap_bin
    with _probe_lock:
        _bwrap_probed = False
        _bwrap_bin = ""


def backend_name() -> str:
    """Name of the sandbox this platform can use, whether or not it is active."""
    if sys.platform == "darwin":
        return "seatbelt"
    if sys.platform == "linux":
        return "bwrap"
    return "none"


def sandbox_available() -> bool:
    """True when an OS sandbox can be applied to a command on this machine."""
    if os.environ.get("GEMINI_HANDS_NO_SANDBOX") == "1":
        return False
    if sys.platform == "darwin":
        return _seatbelt_ready()
    if sys.platform == "linux":
        return usable_bwrap_path() != ""
    return False


def usable_bwrap_path() -> str:
    """Return a bwrap binary that survived the same probe the Go server uses."""
    global _bwrap_probed, _bwrap_bin
    with _probe_lock:
        if _bwrap_probed:
            return _bwrap_bin
        _bwrap_probed = True
        binary = shutil.which("bwrap") or ""
        if not binary:
            _bwrap_bin = ""
            return ""
        try:
            completed = subprocess.run(
                [
                    binary,
                    "--ro-bind", "/", "/",
                    "--dev", "/dev",
                    "--proc", "/proc",
                    "--tmpfs", "/tmp",
                    "--die-with-parent",
                    "--", "/bin/sh", "-c", "true",
                ],
                stdout=subprocess.DEVNULL,
                stderr=subprocess.DEVNULL,
                timeout=2,
                check=False,
            )
        except (OSError, subprocess.TimeoutExpired):
            _bwrap_bin = ""
            return ""
        _bwrap_bin = binary if completed.returncode == 0 else ""
        return _bwrap_bin


def wrap_sandbox_command(argv: list[str], workspace: str, extra_denied: list[str]) -> list[str]:
    """Wrap ``argv`` in the platform sandbox. Unchanged when the backend is missing."""
    if not argv:
        return argv
    if sys.platform == "linux":
        binary = usable_bwrap_path()
        if not binary:
            return list(argv)
        ssh, deny = partition_sandbox_paths([str(path) for path in _sensitive_roots()])
        deny.extend(extra_denied)
        # Read-only ~/.ssh first, then full masks, so an audit file inside
        # ~/.ssh stays hidden and other credential directories stay masked.
        masks = collect_bwrap_readonly(workspace, ssh)
        masks.extend(collect_bwrap_masks(workspace, deny))
        return [binary, *build_bwrap_args(workspace, masks, argv[0], argv[1:])]
    if sys.platform == "darwin":
        if not _seatbelt_ready():
            return list(argv)
        ssh, deny = partition_sandbox_paths(_seatbelt_sensitive_paths())
        deny.extend(extra_denied)
        profile = seatbelt_profile(workspace, default_temp_dirs(), deny, ssh)
        return [SANDBOX_EXEC, "-p", profile, *argv]
    return list(argv)


def collect_bwrap_masks(workspace: str, deny_paths: list[str]) -> list[tuple[str, str]]:
    """Return ``(path, "dir"|"file")`` masks. Skip missing paths, ``/``, and ancestors of the workspace."""
    ws = _canonical(workspace)
    seen: set[str] = set()
    out: list[tuple[str, str]] = []
    for raw in deny_paths:
        text = raw.strip()
        if not text:
            continue
        for cand in (_clean(text), _canonical(text)):
            if not cand or cand == "/" or cand in seen:
                continue
            seen.add(cand)
            if cand == ws or _is_within(ws, cand):
                continue
            try:
                is_dir = os.path.isdir(cand)
            except OSError:
                continue
            if not os.path.exists(cand):
                continue
            out.append((cand, "dir" if is_dir else "file"))
    return out


def build_bwrap_args(workspace: str, masks: list[tuple[str, str]], cmd_path: str, cmd_args: list[str]) -> list[str]:
    """Argument vector for ``bwrap``, without the ``bwrap`` binary itself."""
    ws = _canonical(workspace)
    args = [
        "--ro-bind", "/", "/",
        "--dev", "/dev",
        "--proc", "/proc",
        "--tmpfs", "/tmp",
        "--setenv", "TMPDIR", "/tmp",
        "--bind", ws, ws,
        "--chdir", ws,
        "--die-with-parent",
    ]
    for path, kind in masks:
        if kind == "dir":
            args.extend(["--tmpfs", path])
        elif kind == "ro":
            args.extend(["--ro-bind", path, path])
        else:
            args.extend(["--ro-bind", "/dev/null", path])
    args.append("--")
    args.append(cmd_path)
    args.extend(cmd_args)
    return args


def default_temp_dirs() -> list[str]:
    out: list[str] = []
    seen: set[str] = set()
    for raw in ("/private/tmp", tempfile.gettempdir()):
        if not raw.strip():
            continue
        clean = _canonical(raw)
        if not clean or clean == "/" or clean in seen:
            continue
        seen.add(clean)
        out.append(clean)
    return out


def seatbelt_profile(
    workspace: str,
    temp_dirs: list[str],
    deny_paths: list[str],
    read_only_paths: list[str] | None = None,
) -> str:
    """Seatbelt profile: writes only inside the workspace and temp dirs.

    ``deny_paths`` cannot be read or written. ``read_only_paths`` (``~/.ssh``)
    stay readable so SSH Host aliases and keys work, and writes to them are
    still denied. The model can therefore read SSH private keys.
    """
    ws = _canonical(workspace)
    lines = [
        "(version 1)",
        "(allow default)",
        "(deny file-write*)",
        "(allow file-write*",
        f'    (subpath "{_sbpl(ws)}")',
    ]
    seen_allow = {ws}
    for directory in temp_dirs:
        if not directory.strip():
            continue
        clean = _canonical(directory)
        if not clean or clean == "/" or clean in seen_allow:
            continue
        seen_allow.add(clean)
        lines.append(f'    (subpath "{_sbpl(clean)}")')
    for literal in (
        "/dev/null",
        "/dev/zero",
        "/dev/tty",
        "/dev/stdout",
        "/dev/stderr",
        "/dev/dtracehelper",
    ):
        lines.append(f'    (literal "{literal}")')
    lines.append('    (subpath "/dev/fd"))')
    lines.append(f'(deny file-write-unlink (literal "{_sbpl(ws)}"))')
    lines.append('(deny file-read* file-write* (regex #"^/dev/r?disk"))')

    _append_seatbelt_deny(
        lines,
        "file-read* file-write*",
        _expand_sandbox_paths(deny_paths, workspace, skip_ancestors=False),
    )
    # Last matching rule wins. This write deny comes after the workspace
    # write allow, so ~/.ssh stays read-only even when it sits inside the
    # workspace. It does not deny file-read*.
    _append_seatbelt_deny(
        lines,
        "file-write*",
        _expand_sandbox_paths(read_only_paths or [], workspace, skip_ancestors=True),
    )
    return "\n".join(lines) + "\n"


def partition_sandbox_paths(paths: list[str]) -> tuple[list[str], list[str]]:
    """Split paths into ``~/.ssh`` (read-only) and everything else (fully masked).

    ``~/.ssh`` stays on the command-guard sensitive list. Only the sandbox
    read deny changes: the directory can be read, and writes are still denied.
    """
    ssh: list[str] = []
    other: list[str] = []
    for path in paths:
        if _is_ssh_read_only_path(path):
            ssh.append(path)
        else:
            other.append(path)
    return ssh, other


def collect_bwrap_readonly(workspace: str, paths: list[str]) -> list[tuple[str, str]]:
    """Return ``(path, "ro")`` binds. Skip missing paths, ``/``, and ancestors of the workspace.

    A read-only bind keeps SSH config, known_hosts, and private keys visible.
    Writes fail. The model can read SSH private keys.
    """
    out: list[tuple[str, str]] = []
    for cand in _expand_sandbox_paths(paths, workspace, skip_ancestors=True):
        try:
            if not os.path.exists(cand):
                continue
        except OSError:
            continue
        out.append((cand, "ro"))
    return out


def _append_seatbelt_deny(lines: list[str], operations: str, paths: list[str]) -> None:
    if not paths:
        return
    lines.append(f"(deny {operations}")
    last = len(paths) - 1
    for index, path in enumerate(paths):
        suffix = ")" if index == last else ""
        lines.append(f'    (subpath "{_sbpl(path)}"){suffix}')


def _expand_sandbox_paths(paths: list[str], workspace: str, *, skip_ancestors: bool) -> list[str]:
    """Clean and canonical forms. Optionally skip strict ancestors of ``workspace``."""
    ws = _canonical(workspace)
    out: list[str] = []
    seen: set[str] = set()

    def add(cand: str) -> None:
        if not cand or cand == "/" or cand in seen:
            return
        if skip_ancestors and _is_within(ws, cand):
            return
        seen.add(cand)
        out.append(cand)

    for raw in paths:
        text = raw.strip()
        if not text:
            continue
        clean = _clean(text)
        if not clean or clean == "/":
            continue
        add(clean)
        add(_canonical(clean))
    return out


def _ssh_path_keys() -> set[str]:
    home = Path.home()
    ssh = home / ".ssh"
    keys: set[str] = set()

    def add(text: str) -> None:
        if text and text != "/":
            keys.add(text)

    add(_clean(str(ssh)))
    add(_canonical(str(ssh)))
    try:
        resolved = os.path.realpath(ssh)
    except OSError:
        resolved = ""
    if resolved:
        add(_clean(resolved))
        add(_canonical(resolved))
    return keys


def _is_ssh_read_only_path(path: str) -> bool:
    keys = _ssh_path_keys()
    if not keys:
        return False
    if _clean(path) in keys or _canonical(path) in keys:
        return True
    try:
        resolved = os.path.realpath(path)
    except OSError:
        return False
    return bool(resolved) and (_clean(resolved) in keys or _canonical(resolved) in keys)


def _seatbelt_ready() -> bool:
    try:
        info = os.stat(SANDBOX_EXEC)
    except OSError:
        return False
    return info.st_mode & 0o111 != 0 and os.path.isfile(SANDBOX_EXEC)


def _seatbelt_sensitive_paths() -> list[str]:
    paths = [str(path) for path in _sensitive_roots()]
    home = Path.home()
    keychains = home / "Library" / "Keychains"
    paths.append(str(keychains))
    paths.append(_canonical(str(keychains)))
    return paths


def _sbpl(text: str) -> str:
    out: list[str] = []
    for char in text:
        if char in "\x00\r\n":
            continue
        if char == "\\":
            out.append("\\\\")
        elif char == '"':
            out.append('\\"')
        else:
            out.append(char)
    return "".join(out)


def _clean(path: str) -> str:
    return os.path.normpath(path)


def _canonical(path: str) -> str:
    try:
        return str(Path(path).expanduser().resolve(strict=False))
    except (OSError, RuntimeError):
        return os.path.normpath(os.path.expanduser(path))


def _is_within(path: str, parent: str) -> bool:
    """True when ``path`` is strictly inside ``parent``. Equal paths are not inside."""
    try:
        relative = Path(path).relative_to(parent)
    except ValueError:
        return False
    return relative.parts != ()
