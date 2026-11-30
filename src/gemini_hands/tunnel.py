from __future__ import annotations

import atexit
import json
import os
import re
import shutil
import socket
import subprocess
import threading
from dataclasses import dataclass, replace
from pathlib import Path
from urllib.parse import urlparse

from gemini_hands.config import Config, ConfigError, config_dir, normalize_public_base_url, write_config
from gemini_hands.i18n import t
from gemini_hands.instance import AlreadyRunning, LiveServer, is_our_http, listener_pid

_TRYCLOUDFLARE = re.compile(r"https://[a-z0-9-]+\.trycloudflare\.com", re.I)
_TS_NET = re.compile(r"https://[A-Za-z0-9.-]+\.ts\.net(?::\d+)?", re.I)
_MAC_TAILSCALE = Path("/Applications/Tailscale.app/Contents/MacOS/Tailscale")
_NOT_A_NAMED_HOST = {
    "cloudflare.com",
    "www.cloudflare.com",
    "developers.cloudflare.com",
}


@dataclass
class ServeBind:
    config: Config
    tunnel: TunnelHandle | None
    sock: socket.socket


@dataclass
class TunnelHandle:
    url: str
    process: subprocess.Popen[str]

    def close(self) -> None:
        if self.process.poll() is not None:
            return
        self.process.terminate()
        try:
            self.process.wait(timeout=5)
        except subprocess.TimeoutExpired:
            self.process.kill()


def trycloudflare_url(text: str) -> str | None:
    found = _TRYCLOUDFLARE.search(text)
    return found.group(0) if found else None


def is_named_tunnel_url(url: str | None) -> bool:
    if not url:
        return False
    host = (urlparse(url).hostname or "").lower()
    if not host or host.endswith(".trycloudflare.com") or host in _NOT_A_NAMED_HOST:
        return False
    return True


def needs_auto_tunnel(config: Config) -> bool:
    return config.connect == "cloudflare" and not is_named_tunnel_url(config.public_base_url)


def needs_funnel(config: Config) -> bool:
    return config.connect == "tailscale"


def require_tunnel_tools(config: Config, *, which=shutil.which) -> None:
    if needs_funnel(config):
        ensure_tailscale(which=which)
        return
    if needs_auto_tunnel(config):
        ensure_cloudflared(which=which)


def funnel_url_from_text(text: str) -> str | None:
    found = _TS_NET.search(text)
    return found.group(0) if found else None


def funnel_url_from_status(data: object) -> str | None:
    if not isinstance(data, dict):
        return None
    web = data.get("Web")
    if not isinstance(web, dict):
        return funnel_url_from_text(json.dumps(data))
    for key in web:
        if not isinstance(key, str) or not key.strip():
            continue
        host, sep, port = key.rpartition(":")
        if not sep:
            host, port = key, "443"
        if not host:
            continue
        if port and port != "443":
            return f"https://{host}:{port}"
        return f"https://{host}"
    return funnel_url_from_text(json.dumps(data))


def listen_host_for(config: Config) -> str:
    if config.connect == "public":
        return config.listen_host or "0.0.0.0"
    return config.listen_host or "127.0.0.1"


def _socket_family(host: str) -> socket.AddressFamily:
    return socket.AF_INET6 if ":" in host else socket.AF_INET


def port_is_free(port: int, host: str = "127.0.0.1") -> bool:
    sock = socket.socket(_socket_family(host), socket.SOCK_STREAM)
    try:
        sock.setsockopt(socket.SOL_SOCKET, socket.SO_REUSEADDR, 1)
        sock.bind((host, port))
    except OSError:
        return False
    finally:
        sock.close()
    return True


def listen_holder(port: int) -> str | None:
    if port_is_free(port):
        return None
    try:
        completed = subprocess.run(
            ["lsof", "-nP", f"-iTCP:{port}", "-sTCP:LISTEN"],
            check=False,
            capture_output=True,
            text=True,
            timeout=2,
        )
    except (OSError, subprocess.TimeoutExpired):
        return f"127.0.0.1:{port}"
    for line in completed.stdout.splitlines():
        if not line or line.startswith("COMMAND"):
            continue
        parts = line.split()
        name = parts[0] if parts else "process"
        pid = parts[1] if len(parts) > 1 else "?"
        return f"{name} pid {pid}"
    return f"127.0.0.1:{port}"


def claim_listen_port(preferred: int, host: str = "127.0.0.1") -> tuple[int, str | None]:
    sock, port, holder = take_listen_socket(host, preferred)
    sock.close()
    return port, holder


def take_listen_socket(host: str, preferred: int) -> tuple[socket.socket, int, str | None]:
    occupant = listener_pid(preferred)
    if occupant is not None and occupant != os.getpid() and is_our_http(occupant):
        raise AlreadyRunning(
            LiveServer(
                pid=occupant,
                listen_host=host,
                listen_port=preferred,
                mcp_urls=(f"http://127.0.0.1:{preferred}/mcp",),
            )
        )
    first_holder = None if port_is_free(preferred, host) else listen_holder(preferred) or f"{host}:{preferred}"
    family = _socket_family(host)
    for port in range(preferred, min(preferred + 30, 65536)):
        sock = socket.socket(family, socket.SOCK_STREAM)
        try:
            sock.setsockopt(socket.SOL_SOCKET, socket.SO_REUSEADDR, 1)
            sock.bind((host, port))
        except OSError:
            sock.close()
            continue
        sock.listen(2048)
        sock.set_inheritable(True)
        return sock, port, first_holder if port != preferred else None
    raise ConfigError(t("err.ports_busy", preferred=preferred, holder=first_holder or host))


def find_tailscale(which=shutil.which) -> str | None:
    found = which("tailscale")
    if found:
        return found
    if which is shutil.which and _MAC_TAILSCALE.is_file():
        return str(_MAC_TAILSCALE)
    return None


def ensure_tailscale(*, which=shutil.which) -> str:
    found = find_tailscale(which)
    if found:
        return found
    raise ConfigError(t("err.no_tailscale", install=t("install.tailscale")))


def enable_funnel(
    port: int,
    timeout: float = 30.0,
    *,
    run=subprocess.run,
    which=shutil.which,
    binary: str | None = None,
) -> str:
    path = binary or ensure_tailscale(which=which)
    home = config_dir()
    home.mkdir(parents=True, mode=0o700, exist_ok=True)
    log_path = home / "tailscale.log"

    def logged(argv: list[str]) -> subprocess.CompletedProcess[str]:
        completed = run(argv, check=False, capture_output=True, text=True, timeout=timeout)
        with log_path.open("a", encoding="utf-8") as log:
            log.write(f"$ {' '.join(argv)}\n")
            log.write(completed.stdout or "")
            log.write(completed.stderr or "")
            log.write(f"\nexit {completed.returncode}\n")
        return completed

    try:
        status = logged([path, "status"])
    except (OSError, subprocess.TimeoutExpired) as error:
        raise ConfigError(t("err.tailscale_call", error=error)) from error
    blob = f"{status.stdout}\n{status.stderr}"
    if status.returncode != 0:
        raise ConfigError(_funnel_not_ready(blob))
    if re.search(r"logged out", blob, re.I):
        raise ConfigError(t("err.tailscale_logged_out"))

    try:
        started = logged([path, "funnel", "--bg", "--yes", str(port)])
    except (OSError, subprocess.TimeoutExpired) as error:
        raise ConfigError(t("err.funnel_failed", error=error)) from error
    if started.returncode != 0:
        raise ConfigError(_funnel_failed(f"{started.stderr}\n{started.stdout}"))

    url = funnel_url_from_text(f"{started.stdout}\n{started.stderr}")
    if url is None:
        url = _read_funnel_url(path, logged)
    if url is None:
        raise ConfigError(t("err.funnel_no_url"))
    return url


def _read_funnel_url(path: str, logged) -> str | None:
    try:
        payload = logged([path, "funnel", "status", "--json"])
    except (OSError, subprocess.TimeoutExpired):
        payload = None
    if payload is not None and payload.returncode == 0:
        try:
            parsed = funnel_url_from_status(json.loads(payload.stdout or "{}"))
        except json.JSONDecodeError:
            parsed = None
        if parsed:
            return parsed
    try:
        text = logged([path, "funnel", "status"])
    except (OSError, subprocess.TimeoutExpired):
        return None
    return funnel_url_from_text(f"{text.stdout}\n{text.stderr}")


def _funnel_not_ready(detail: str) -> str:
    text = detail.strip() or t("err.funnel_status")
    return t("err.funnel_not_ready", detail=text)


def _funnel_failed(detail: str) -> str:
    text = detail.strip()
    lowered = text.lower()
    if "funnel" in lowered and any(word in lowered for word in ("disabled", "not enabled", "access denied", "acl")):
        return t("err.funnel_acl")
    if text:
        return t("err.funnel_failed", error=text)
    return t("err.funnel_failed_plain")


def ensure_cloudflared(*, which=shutil.which) -> str:
    found = which("cloudflared")
    if found:
        return found
    raise ConfigError(t("err.no_cloudflared", install=t("install.cloudflared")))


def start_quick_tunnel(
    port: int,
    timeout: float = 45.0,
    *,
    popen=subprocess.Popen,
    binary: str | None = None,
) -> TunnelHandle:
    path = binary or ensure_cloudflared()
    home = config_dir()
    home.mkdir(parents=True, mode=0o700, exist_ok=True)
    log_path = home / "cloudflared.log"
    proc = popen(
        [path, "tunnel", "--url", f"http://127.0.0.1:{port}", "--no-autoupdate"],
        stdout=subprocess.PIPE,
        stderr=subprocess.STDOUT,
        text=True,
        start_new_session=True,
        bufsize=1,
    )
    ready = threading.Event()
    found: list[str] = []

    def pump() -> None:
        assert proc.stdout is not None
        with log_path.open("a", encoding="utf-8") as log:
            for line in proc.stdout:
                log.write(line)
                log.flush()
                url = trycloudflare_url(line)
                if url and not found:
                    found.append(url)
                    ready.set()
        if not found:
            ready.set()

    threading.Thread(target=pump, daemon=True).start()
    if not ready.wait(timeout):
        TunnelHandle("", proc).close()
        raise ConfigError(t("err.tunnel_timeout"))
    if not found:
        raise ConfigError(t("err.no_trycloudflare"))
    return TunnelHandle(found[0], proc)


def bind_for_serve(config: Config, opener=start_quick_tunnel, funnel=enable_funnel) -> ServeBind:
    if opener is start_quick_tunnel and funnel is enable_funnel:
        require_tunnel_tools(config)
    host = listen_host_for(config)
    sock, port, holder = take_listen_socket(host, config.listen_port)
    handle = None
    try:
        changed = False
        if port != config.listen_port:
            extra = f" ({holder})" if holder and config.language == "en" else f"（{holder}）" if holder else ""
            print(t("cli.port_in_use", language=config.language, preferred=config.listen_port, extra=extra, port=port))
            config = replace(config, listen_port=port)
            changed = True
        if needs_auto_tunnel(config):
            handle = opener(config.listen_port)
            config = replace(config, public_base_url=normalize_public_base_url(handle.url))
            changed = True
            atexit.register(handle.close)
        elif needs_funnel(config):
            url = normalize_public_base_url(funnel(config.listen_port))
            if url != config.public_base_url:
                config = replace(config, public_base_url=url)
                changed = True
        if changed:
            write_config(config)
    except BaseException:
        sock.close()
        if handle is not None:
            handle.close()
        raise
    return ServeBind(config, handle, sock)
