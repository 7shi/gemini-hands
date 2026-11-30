from __future__ import annotations

import re
import shutil
import subprocess
from dataclasses import dataclass
from pathlib import Path

from gemini_hands.config import DEFAULT_PORT, Config, ConfigError, parse_config
from gemini_hands.i18n import current_language, t

CONNECT_CHOICES = ("local", "tailscale", "cloudflare", "public")


def mode_labels(language: str | None = None) -> tuple[tuple[str, str], ...]:
    return tuple((mode, t(f"mode.{mode}", language=language)) for mode in CONNECT_CHOICES)


def url_label(mode: str, language: str | None = None) -> str:
    return t(f"url.{mode}", language=language)


def url_placeholder(mode: str, language: str | None = None) -> str:
    return t(f"placeholder.{mode}", language=language)

_HTTPS_URL = re.compile(r"https://[A-Za-z0-9._:-]+")


@dataclass(frozen=True)
class SetupResult:
    config: Config
    start: bool
    created: bool
    token: str
    path: Path


def config_from_form(
    connect: str,
    port_text: str,
    public_url: str,
    hold_ms: int = 45_000,
    workspace: str = "~",
    language: str | None = None,
    listen_host: str | None = None,
) -> Config:
    try:
        port = int(port_text.strip())
    except ValueError as error:
        raise ConfigError(t("err.port_int", language=language)) from error
    url = public_url.strip()
    if connect == "public" and not url:
        raise ConfigError(t("missing_url.public", language=language))
    raw = {
        "connect": connect,
        "listenHost": listen_host,
        "listenPort": port,
        "publicBaseUrl": None if connect == "local" or not url else url,
        "holdMs": hold_ms,
        "workspace": workspace,
        "language": language or current_language(),
    }
    return parse_config(raw)


def first_https_url(text: str, prefer: str | None = None) -> str | None:
    found = [match.rstrip(".,)") for match in _HTTPS_URL.findall(text)]
    if prefer:
        for url in found:
            if prefer in url:
                return url
        return None
    return found[0] if found else None


def detect_public_url(connect: str) -> str | None:
    if connect == "tailscale":
        chunks = [_command_output(["tailscale", "funnel", "status"]), _command_output(["tailscale", "serve", "status"])]
        return first_https_url("\n".join(chunks))
    return None


def tunnel_command(connect: str, port: int) -> str | None:
    if connect == "tailscale":
        return f"tailscale funnel --bg {port}"
    if connect == "cloudflare":
        return f"cloudflared tunnel --url http://127.0.0.1:{port}"
    return None


def mode_guide(connect: str, port: int, language: str | None = None) -> str:
    listen = f"127.0.0.1:{port}"
    if connect == "local":
        return t("guide.local", language=language, port=port)
    if connect == "tailscale":
        missing = "" if shutil.which("tailscale") else t("guide.missing_tailscale", language=language)
        return t("guide.tailscale", language=language, missing=missing, port=port, listen=listen)
    if connect == "cloudflare":
        missing = "" if shutil.which("cloudflared") else t("guide.missing_cloudflared", language=language)
        return t("guide.cloudflare", language=language, missing=missing, listen=listen)
    return t("guide.public", language=language, port=port)


def preview_text(
    connect: str,
    port_text: str,
    public_url: str,
    workspace: str = "~",
    language: str | None = None,
) -> str:
    try:
        port = int(port_text.strip())
    except ValueError:
        return t("preview.port_int", language=language)
    listen_host = "0.0.0.0" if connect == "public" else "127.0.0.1"
    from gemini_hands.config import ConfigError, expand_workspace

    try:
        work = str(expand_workspace(workspace))
    except ConfigError as error:
        return str(error)
    lines = [
        t("preview.listen", language=language, host=listen_host, port=port),
        t("preview.local_client", language=language, port=port),
        t("preview.workspace", language=language, work=work),
    ]
    if connect == "local":
        lines.append(t("preview.gemini_no", language=language))
        return "\n".join(lines)
    host = _public_host(public_url)
    if host:
        lines.append(t("preview.gemini_url", language=language, url=host))
        if connect == "cloudflare" and "trycloudflare.com" in host:
            lines.append(t("preview.cloudflare_temp", language=language))
    elif connect == "cloudflare":
        lines.append(t("preview.cloudflare_auto", language=language))
    elif connect == "tailscale":
        lines.append(t("preview.tailscale_auto", language=language))
    else:
        lines.append(t("preview.need_https", language=language))
    return "\n".join(lines)


def client_lines(config: Config) -> list[str]:
    return preview_text(
        config.connect,
        str(config.listen_port),
        config.public_base_url or "",
        config.workspace or "~",
        language=config.language,
    ).splitlines()


def _public_host(value: str) -> str | None:
    text = value.strip().rstrip("/")
    if text.endswith("/mcp"):
        text = text[:-4]
    if not text.lower().startswith("https://"):
        return None
    return text


def _command_output(argv: list[str]) -> str:
    try:
        completed = subprocess.run(argv, check=False, capture_output=True, text=True, timeout=3)
    except (OSError, subprocess.TimeoutExpired):
        return ""
    return f"{completed.stdout}\n{completed.stderr}"


def default_port_text(config: Config | None) -> str:
    return str(config.listen_port if config else DEFAULT_PORT)


def default_workspace_text(config: Config | None) -> str:
    if config and config.workspace:
        return config.workspace
    return str(Path.home())
