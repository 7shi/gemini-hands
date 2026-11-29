from __future__ import annotations

import json
import os
import signal
import subprocess
import time
from dataclasses import dataclass

from gemini_hands.config import Config, config_dir, resolve_endpoint


@dataclass(frozen=True)
class LiveServer:
    pid: int
    listen_host: str
    listen_port: int
    mcp_urls: tuple[str, ...]


class AlreadyRunning(RuntimeError):
    def __init__(self, live: LiveServer) -> None:
        self.live = live
        super().__init__(format_live(live))


def instance_path() -> str:
    return str(config_dir() / "http.json")


def find_running_server(config: Config | None = None) -> LiveServer | None:
    me = os.getpid()
    recorded = _read_recorded()
    if recorded is not None and recorded.pid != me and _still_serving(recorded):
        return recorded
    if recorded is not None and not _still_serving(recorded):
        clear_instance(force=True)
    if config is None:
        return None
    pid = listener_pid(config.listen_port)
    if pid is None or pid == me:
        return None
    if not is_our_http(pid):
        return None
    endpoint = resolve_endpoint(config)
    return LiveServer(
        pid=pid,
        listen_host=endpoint.listen_host,
        listen_port=config.listen_port,
        mcp_urls=endpoint.mcp_urls,
    )


def record_instance(config: Config) -> None:
    endpoint = resolve_endpoint(config)
    path = config_dir() / "http.json"
    path.parent.mkdir(parents=True, mode=0o700, exist_ok=True)
    payload = {
        "pid": os.getpid(),
        "listenHost": endpoint.listen_host,
        "listenPort": endpoint.listen_port,
        "mcpUrls": list(endpoint.mcp_urls),
    }
    path.write_text(json.dumps(payload, indent=2) + "\n", encoding="utf-8")
    path.chmod(0o600)


def clear_instance(*, force: bool = False) -> None:
    path = config_dir() / "http.json"
    try:
        raw = json.loads(path.read_text(encoding="utf-8"))
    except (OSError, json.JSONDecodeError):
        return
    if not force and raw.get("pid") not in {None, os.getpid()}:
        return
    try:
        path.unlink()
    except OSError:
        return


def stop_running_server(config: Config | None = None, timeout: float = 5.0) -> LiveServer | None:
    live = find_running_server(config)
    if live is None:
        return None
    try:
        os.kill(live.pid, signal.SIGTERM)
    except ProcessLookupError:
        clear_instance(force=True)
        return live
    deadline = time.time() + timeout
    while time.time() < deadline:
        if not process_is_alive(live.pid):
            break
        time.sleep(0.05)
    if process_is_alive(live.pid):
        try:
            os.kill(live.pid, signal.SIGKILL)
        except ProcessLookupError:
            pass
    clear_instance(force=True)
    return live


def format_live(live: LiveServer) -> str:
    from gemini_hands.i18n import t

    urls = "\n".join(f"  {url}" for url in live.mcp_urls)
    return t("live.running", pid=live.pid, host=live.listen_host, port=live.listen_port, urls=urls)


def is_our_http(pid: int) -> bool:
    command = process_command(pid).lower()
    if not command:
        return False
    if "cloudflared" in command:
        return False
    pythonish = "python" in command or "/uv " in command or command.startswith("uv ")
    if not pythonish:
        return False
    names = ("gemini-hands", "gemini_hands", "gemini-space", "gemini_space")
    if not any(name in command for name in names):
        return False
    return "stdio" not in command.split()


def process_is_alive(pid: int) -> bool:
    try:
        os.kill(pid, 0)
    except OSError:
        return False
    return True


def process_command(pid: int) -> str:
    try:
        completed = subprocess.run(
            ["ps", "-p", str(pid), "-o", "command="],
            check=False,
            capture_output=True,
            text=True,
            timeout=2,
        )
    except (OSError, subprocess.TimeoutExpired):
        return ""
    return completed.stdout.strip()


def listener_pid(port: int) -> int | None:
    try:
        completed = subprocess.run(
            ["lsof", "-nP", "-t", f"-iTCP:{port}", "-sTCP:LISTEN"],
            check=False,
            capture_output=True,
            text=True,
            timeout=2,
        )
    except (OSError, subprocess.TimeoutExpired):
        return None
    for line in completed.stdout.splitlines():
        line = line.strip()
        if line.isdigit():
            return int(line)
    return None


def _read_recorded() -> LiveServer | None:
    path = config_dir() / "http.json"
    if not path.exists():
        return None
    try:
        raw = json.loads(path.read_text(encoding="utf-8"))
    except (OSError, json.JSONDecodeError):
        return None
    pid = raw.get("pid")
    port = raw.get("listenPort")
    host = raw.get("listenHost")
    urls = raw.get("mcpUrls")
    if not isinstance(pid, int) or not isinstance(port, int) or not isinstance(host, str):
        return None
    if not isinstance(urls, list) or not all(isinstance(item, str) for item in urls):
        urls = [f"http://127.0.0.1:{port}/mcp"]
    return LiveServer(pid=pid, listen_host=host, listen_port=port, mcp_urls=tuple(urls))


def _still_serving(live: LiveServer) -> bool:
    if not process_is_alive(live.pid):
        return False
    holder = listener_pid(live.listen_port)
    if holder == live.pid:
        return True
    return is_our_http(live.pid)
