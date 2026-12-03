"""OS sandbox for ``run_command``, matching the Go native server.

Linux uses bubblewrap (``bwrap``) when a short probe succeeds. macOS uses
Seatbelt (``sandbox-exec``) when a short probe succeeds (which disables it cleanly
if the host app already runs inside a macOS sandbox). Otherwise, and when
``GEMINI_HANDS_NO_SANDBOX=1`` is set, sandboxing is ``none`` and the existing
Confirm / Refuse guard stays in force.

Both Seatbelt and bubblewrap provide an isolated writable virtual ``$HOME``
populated with harmless git/ssh-client configs so CLI caches and tool states can
write cleanly without touching the host ``$HOME``. Sensitive credential roots
(including ``~/.ssh`` private keys) and personal directories (``Documents``,
``Desktop``, ``Downloads``, shell histories) stay masked/denied, while only safe
SSH client metadata (``config``, ``known_hosts``, ``known_hosts2``) and
explicit ``--sandbox-ro`` paths are allowed read-only.
"""

from __future__ import annotations

import os
import shutil
import stat
import subprocess
import sys
import tempfile
import threading
from collections.abc import Mapping
from pathlib import Path

from gemini_hands.guard import _sensitive_roots

SANDBOX_EXEC = "/usr/bin/sandbox-exec"
MAX_PROJECTED_CONFIG_BYTES = 256 * 1024

_SAFE_SSH_FILE_NAMES = ("config", "known_hosts", "known_hosts2")
_PERSONAL_HOME_DIRS = ("Documents", "Desktop", "Downloads")
_PERSONAL_HOME_FILES = (".zsh_history", ".bash_history", ".python_history")
_HARMLESS_HOME_CONFIGS: tuple[tuple[str, int], ...] = (
    (".gitconfig", 0o444),
    (".gitignore_global", 0o444),
    (os.path.join(".config", "git", "config"), 0o444),
    (os.path.join(".config", "git", "ignore"), 0o444),
    (os.path.join(".config", "git", "attributes"), 0o444),
    (os.path.join(".ssh", "config"), 0o400),
    (os.path.join(".ssh", "known_hosts"), 0o400),
    (os.path.join(".ssh", "known_hosts2"), 0o400),
)

_probe_lock = threading.Lock()
_bwrap_probed = False
_bwrap_bin = ""
_seatbelt_probed = False
_seatbelt_usable = False


def clear_probe_cache() -> None:
    """Forget the cached sandbox probes. Tests use this."""
    global _bwrap_probed, _bwrap_bin, _seatbelt_probed, _seatbelt_usable
    with _probe_lock:
        _bwrap_probed = False
        _bwrap_bin = ""
        _seatbelt_probed = False
        _seatbelt_usable = False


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


def normalize_readonly_paths(paths: list[str]) -> list[str]:
    out: list[str] = []
    seen: set[str] = set()
    for raw in paths:
        text = raw.strip()
        if not text:
            continue
        expanded = os.path.expanduser(text)
        if not os.path.isabs(expanded):
            expanded = os.path.abspath(expanded)
        clean = _clean(expanded)
        if not clean or clean == "/" or clean in seen:
            continue
        seen.add(clean)
        out.append(clean)
    return out


def ssh_dir_paths(home: str) -> list[str]:
    if not home.strip():
        return []
    ssh = Path(home) / ".ssh"
    try:
        if not ssh.is_dir():
            return []
    except OSError:
        return []
    out: list[str] = []
    seen: set[str] = set()

    def add(p: str) -> None:
        if not p or p in {"/", "."}:
            return
        clean = _clean(p)
        if clean and clean not in seen:
            seen.add(clean)
            out.append(clean)
        canon = _canonical(clean)
        if canon and canon != "/" and canon not in seen:
            seen.add(canon)
            out.append(canon)

    add(str(ssh))
    try:
        resolved = os.path.realpath(ssh)
    except OSError:
        resolved = ""
    if resolved:
        add(resolved)
    return out


def safe_ssh_files(home: str) -> list[str]:
    dirs = ssh_dir_paths(home)
    if not dirs:
        return []
    out: list[str] = []
    seen: set[str] = set()

    def add_file(p: str) -> None:
        clean = _clean(p)
        if clean and clean not in seen:
            seen.add(clean)
            out.append(clean)
        canon = _canonical(clean)
        if canon and canon != "/" and canon not in seen:
            seen.add(canon)
            out.append(canon)

    for directory in dirs:
        for name in _SAFE_SSH_FILE_NAMES:
            cand = os.path.join(directory, name)
            try:
                st = os.stat(cand)
            except OSError:
                continue
            if not stat.S_ISREG(st.st_mode):
                continue
            add_file(cand)
            try:
                resolved = os.path.realpath(cand)
            except OSError:
                resolved = ""
            if resolved:
                add_file(resolved)
    return out


def personal_deny_paths(home: str, workspace: str) -> list[str]:
    if not home.strip():
        return []
    ws = _canonical(workspace)
    out: list[str] = []
    for rel in _PERSONAL_HOME_DIRS:
        cand = os.path.join(home, rel)
        canon = _canonical(cand)
        if canon == ws or _is_within(ws, canon) or _clean(cand) == ws:
            continue
        out.append(cand)
    for rel in _PERSONAL_HOME_FILES:
        out.append(os.path.join(home, rel))
    return out


def prepare_sandbox_home(real_home: str) -> str:
    directory = tempfile.mkdtemp(prefix="gemini-hands-home-")
    directory = _canonical(directory)
    try:
        os.chmod(directory, 0o700)
    except OSError:
        pass
    for rel in (
        ".config",
        os.path.join(".config", "git"),
        ".cache",
        os.path.join(".local", "share"),
        os.path.join(".local", "state"),
        ".ssh",
    ):
        os.makedirs(os.path.join(directory, rel), mode=0o700, exist_ok=True)
    if not real_home.strip():
        return directory
    for rel, mode in _HARMLESS_HOME_CONFIGS:
        src = os.path.join(real_home, rel)
        try:
            st = os.stat(src)
            if not stat.S_ISREG(st.st_mode) or st.st_size > MAX_PROJECTED_CONFIG_BYTES:
                continue
            data = Path(src).read_bytes()
        except OSError:
            continue
        dst = os.path.join(directory, rel)
        try:
            os.makedirs(os.path.dirname(dst), mode=0o700, exist_ok=True)
            fd = os.open(dst, os.O_CREAT | os.O_WRONLY | os.O_TRUNC, mode)
            try:
                os.write(fd, data[:MAX_PROJECTED_CONFIG_BYTES])
            finally:
                os.close(fd)
            os.chmod(dst, mode)
        except OSError:
            continue
    return directory


def sandbox_env_overrides(
    real_home: str,
    sandbox_home: str,
    existing: Mapping[str, str] | None = None,
) -> dict[str, str]:
    if not sandbox_home.strip():
        return {}
    out: dict[str, str] = {
        "HOME": sandbox_home,
        "XDG_CONFIG_HOME": os.path.join(sandbox_home, ".config"),
        "XDG_CACHE_HOME": os.path.join(sandbox_home, ".cache"),
        "XDG_DATA_HOME": os.path.join(sandbox_home, ".local", "share"),
        "XDG_STATE_HOME": os.path.join(sandbox_home, ".local", "state"),
    }

    def set_if_unset(key: str, val: str) -> None:
        if existing and existing.get(key):
            return
        out[key] = val

    set_if_unset("GOCACHE", os.path.join(sandbox_home, ".cache", "go-build"))
    set_if_unset("npm_config_cache", os.path.join(sandbox_home, ".cache", "npm"))
    set_if_unset("UV_CACHE_DIR", os.path.join(sandbox_home, ".cache", "uv"))

    if real_home.strip():
        for key, rel in (("GOPATH", "go"), ("CARGO_HOME", ".cargo"), ("RUSTUP_HOME", ".rustup")):
            cand = os.path.join(real_home, rel)
            try:
                if os.path.isdir(cand):
                    set_if_unset(key, cand)
            except OSError:
                pass
    return out


def wrap_sandbox_command(
    argv: list[str],
    workspace: str,
    extra_denied: list[str],
    *,
    sandbox_home: str = "",
    extra_ro: list[str] | None = None,
) -> list[str]:
    """Wrap ``argv`` in the platform sandbox. Unchanged when the backend is missing."""
    if not argv:
        return argv
    home = str(Path.home())
    if sys.platform == "linux":
        binary = usable_bwrap_path()
        if not binary:
            return list(argv)
        deny = [str(path) for path in _sensitive_roots()]
        deny.extend(personal_deny_paths(home, workspace))
        masks = collect_bwrap_masks(workspace, deny)
        masks.extend(collect_bwrap_readonly(workspace, safe_ssh_files(home)))
        if extra_ro:
            masks.extend(collect_bwrap_readonly(workspace, extra_ro))
        masks.extend(collect_bwrap_masks(workspace, extra_denied))
        return [binary, *build_bwrap_args(workspace, masks, argv[0], argv[1:], sandbox_home=sandbox_home)]
    if sys.platform == "darwin":
        if not _seatbelt_ready():
            return list(argv)
        deny = _seatbelt_sensitive_paths()
        deny.extend(personal_deny_paths(home, workspace))
        profile = seatbelt_profile(
            workspace,
            default_temp_dirs(),
            deny,
            sandbox_home=sandbox_home,
            ssh_meta_dirs=ssh_dir_paths(home),
            allow_read_literals=safe_ssh_files(home),
            allow_read_subpaths=extra_ro or [],
            audit_denied=extra_denied,
        )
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


def collect_bwrap_readonly(workspace: str, paths: list[str]) -> list[tuple[str, str]]:
    """Return ``(path, "ro")`` binds. Skip missing paths, ``/``, and ancestors of the workspace."""
    out: list[tuple[str, str]] = []
    for cand in _expand_sandbox_paths(paths, workspace, skip_ancestors=True):
        try:
            if not os.path.exists(cand):
                continue
        except OSError:
            continue
        out.append((cand, "ro"))
    return out


def build_bwrap_args(
    workspace: str,
    masks: list[tuple[str, str]],
    cmd_path: str,
    cmd_args: list[str],
    *,
    sandbox_home: str = "",
) -> list[str]:
    """Argument vector for ``bwrap``, without the ``bwrap`` binary itself."""
    ws = _canonical(workspace)
    args = [
        "--ro-bind", "/", "/",
        "--dev", "/dev",
        "--proc", "/proc",
        "--tmpfs", "/tmp",
        "--setenv", "TMPDIR", "/tmp",
        "--bind", ws, ws,
    ]
    if sandbox_home.strip():
        vhome = _canonical(sandbox_home)
        args.extend(["--bind", vhome, vhome, "--setenv", "HOME", vhome])
        vssh = os.path.join(vhome, ".ssh")
        if os.path.isdir(vssh):
            args.extend(["--ro-bind", vssh, vssh])
    args.extend(["--chdir", ws, "--die-with-parent"])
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
    *,
    sandbox_home: str = "",
    ssh_meta_dirs: list[str] | None = None,
    allow_read_literals: list[str] | None = None,
    allow_read_subpaths: list[str] | None = None,
    audit_denied: list[str] | None = None,
) -> str:
    """Seatbelt profile matching the Go native server's A1 policy."""
    ws = _canonical(workspace)
    vhome = _canonical(sandbox_home) if sandbox_home.strip() else ""
    lines = [
        "(version 1)",
        "(allow default)",
        "(deny file-write*)",
        "(allow file-write*",
        f'    (subpath "{_sbpl(ws)}")',
    ]
    seen_allow = {ws}
    if vhome:
        lines.append(f'    (subpath "{_sbpl(vhome)}")')
        seen_allow.add(vhome)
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
    if vhome:
        lines.append(f'(deny file-write* (subpath "{_sbpl(os.path.join(vhome, ".ssh"))}"))')
    lines.append('(deny file-read* file-write* (regex #"^/dev/r?disk"))')

    _append_seatbelt_rule(
        lines, "deny", "file-read* file-write*", "subpath",
        _expand_sandbox_paths(deny_paths, ws, skip_ancestors=False),
    )
    _append_seatbelt_rule(lines, "allow", "file-read-metadata", "literal", _unique_non_empty(ssh_meta_dirs or []))
    _append_seatbelt_rule(lines, "allow", "file-read*", "literal", _unique_non_empty(allow_read_literals or []))
    _append_seatbelt_rule(
        lines, "allow", "file-read*", "subpath",
        _expand_sandbox_paths(allow_read_subpaths or [], ws, skip_ancestors=False),
    )
    _append_seatbelt_rule(
        lines, "deny", "file-write*", "subpath",
        [
            p
            for p in _expand_sandbox_paths(allow_read_subpaths or [], ws, skip_ancestors=True)
            if not vhome or (p != vhome and not _is_within(vhome, p))
        ],
    )
    _append_seatbelt_rule(
        lines, "deny", "file-read* file-write*", "subpath",
        _expand_sandbox_paths(audit_denied or [], ws, skip_ancestors=False),
    )
    return "\n".join(lines) + "\n"


def _append_seatbelt_rule(lines: list[str], verb: str, ops: str, matcher: str, paths: list[str]) -> None:
    if not paths:
        return
    lines.append(f"({verb} {ops}")
    last = len(paths) - 1
    for index, path in enumerate(paths):
        suffix = ")" if index == last else ""
        lines.append(f'    ({matcher} "{_sbpl(path)}"){suffix}')


def _unique_non_empty(paths: list[str]) -> list[str]:
    out: list[str] = []
    seen: set[str] = set()
    for raw in paths:
        p = raw.strip()
        if not p or p == "/" or p in seen:
            continue
        seen.add(p)
        out.append(p)
    return out


def _expand_sandbox_paths(paths: list[str], workspace: str, *, skip_ancestors: bool) -> list[str]:
    """Clean and canonical forms. Optionally skip workspace and its strict ancestors."""
    ws = _canonical(workspace)
    out: list[str] = []
    seen: set[str] = set()

    def add(cand: str) -> None:
        if not cand or cand == "/" or cand in seen:
            return
        if skip_ancestors and (cand == ws or _is_within(ws, cand)):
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


def _seatbelt_ready() -> bool:
    global _seatbelt_probed, _seatbelt_usable
    with _probe_lock:
        if _seatbelt_probed:
            return _seatbelt_usable
        _seatbelt_probed = True
        try:
            info = os.stat(SANDBOX_EXEC)
        except OSError:
            _seatbelt_usable = False
            return False
        if info.st_mode & 0o111 == 0 or not os.path.isfile(SANDBOX_EXEC):
            _seatbelt_usable = False
            return False
        try:
            completed = subprocess.run(
                [SANDBOX_EXEC, "-p", "(version 1)\n(allow default)\n", "/bin/sh", "-c", "true"],
                stdout=subprocess.DEVNULL,
                stderr=subprocess.DEVNULL,
                timeout=2,
                check=False,
            )
            _seatbelt_usable = completed.returncode == 0
        except (OSError, subprocess.TimeoutExpired):
            _seatbelt_usable = False
        return _seatbelt_usable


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
