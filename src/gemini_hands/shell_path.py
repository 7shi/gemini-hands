"""Unix login-shell PATH merge for commands started by a GUI, matching the Go server.

A desktop launcher often hands the process a minimal ``PATH`` (``/usr/bin:/bin``).
The first command probes the user's login shell once and prepends those
directories when the current ``PATH`` is only the system defaults. Set
``GEMINI_HANDS_NO_LOGIN_PATH=1`` to skip the probe.
"""

from __future__ import annotations

import os
import signal
import subprocess
import threading
from pathlib import Path

_PATH_MARKER = "__GEMINI_HANDS_PATH__"
_SYSTEM_DIRS = {"/usr/bin", "/bin", "/usr/sbin", "/sbin"}

_lock = threading.Lock()
_probed = False
_cached_login: list[str] = []


def clear_login_path_cache() -> None:
    global _probed, _cached_login
    with _lock:
        _probed = False
        _cached_login = []


def merge_env_path(base: str) -> str:
    return merge_paths(base, login_path_entries(), fallback_path_entries())


def login_path_entries() -> list[str]:
    global _probed, _cached_login
    if os.environ.get("GEMINI_HANDS_NO_LOGIN_PATH") == "1":
        return []
    with _lock:
        if not _probed:
            _probed = True
            shell = _detect_probe_shell()
            base = Path(shell).name
            probe = f"printf '%s%s%s' '{_PATH_MARKER}' \"$PATH\" '{_PATH_MARKER}'"
            raw = ""
            if base in {"zsh", "bash"}:
                raw = _probe_shell_path(shell, ["-ilc", probe], 3.0)
                if not raw:
                    raw = _probe_shell_path(shell, ["-lc", probe], 1.0)
            else:
                raw = _probe_shell_path(shell, ["-lc", probe], 1.0)
            if raw:
                _cached_login = [entry for entry in raw.split(os.pathsep) if entry]
        return list(_cached_login)


def merge_paths(base: str, login_entries: list[str], fallback: list[str]) -> str:
    base_entries = [entry for entry in base.split(os.pathsep)] if base else []
    if is_minimal_system_path(base):
        groups = (login_entries, base_entries, fallback)
    else:
        groups = (base_entries, login_entries, fallback)
    seen: set[str] = set()
    merged: list[str] = []
    for group in groups:
        for entry in group:
            if not entry or entry in seen:
                continue
            seen.add(entry)
            merged.append(entry)
    return os.pathsep.join(merged)


def is_minimal_system_path(path: str) -> bool:
    if not path.strip():
        return True
    for segment in path.split(os.pathsep):
        if not segment:
            continue
        if segment not in _SYSTEM_DIRS:
            return False
    return True


def extract_marked_path(output: str) -> str:
    start = output.find(_PATH_MARKER)
    if start < 0:
        return ""
    rest = output[start + len(_PATH_MARKER):]
    end = rest.find(_PATH_MARKER)
    if end < 0:
        return ""
    return rest[:end].strip("\r\n")


def fallback_path_entries() -> list[str]:
    candidates = [
        "/opt/homebrew/bin",
        "/opt/homebrew/sbin",
        "/usr/local/bin",
    ]
    home = Path.home()
    candidates.extend(
        [
            str(home / ".local" / "bin"),
            str(home / "go" / "bin"),
            str(home / ".cargo" / "bin"),
        ]
    )
    return [directory for directory in candidates if os.path.isdir(directory)]


def _detect_probe_shell() -> str:
    shell = os.environ.get("SHELL", "").strip()
    if shell.startswith("/") and Path(shell).name in {"zsh", "bash"} and _is_executable(shell):
        return shell
    for candidate in ("/bin/zsh", "/bin/bash", "/bin/sh"):
        if _is_executable(candidate):
            return candidate
    return "/bin/sh"


def _is_executable(path: str) -> bool:
    try:
        info = os.stat(path)
    except OSError:
        return False
    return os.path.isfile(path) and info.st_mode & 0o111 != 0


def _probe_shell_path(shell: str, args: list[str], timeout: float) -> str:
    try:
        process = subprocess.Popen(
            [shell, *args],
            stdin=subprocess.DEVNULL,
            stdout=subprocess.PIPE,
            stderr=subprocess.DEVNULL,
            start_new_session=True,
        )
    except OSError:
        return ""
    try:
        stdout, _ = process.communicate(timeout=timeout)
    except subprocess.TimeoutExpired:
        _kill_group(process)
        try:
            process.communicate(timeout=0.2)
        except subprocess.TimeoutExpired:
            process.kill()
        return ""
    return extract_marked_path(stdout.decode("utf-8", errors="replace"))


def _kill_group(process: subprocess.Popen[bytes]) -> None:
    if process.pid is None:
        return
    try:
        os.killpg(process.pid, signal.SIGKILL)
    except (ProcessLookupError, PermissionError):
        process.kill()
