from __future__ import annotations

import json
import os
from dataclasses import dataclass
from pathlib import Path
from typing import Any
from urllib.parse import urlparse

from gemini_hands.i18n import DEFAULT_LANGUAGE, LANGUAGES, t

CONNECT_MODES = ("local", "tailscale", "cloudflare", "public")
DEFAULT_PORT = 7676
CONFIG_SET_KEYS = {
    "connect": "connect",
    "port": "listenPort",
    "listenport": "listenPort",
    "listen-port": "listenPort",
    "host": "listenHost",
    "listenhost": "listenHost",
    "listen-host": "listenHost",
    "url": "publicBaseUrl",
    "publicurl": "publicBaseUrl",
    "public-url": "publicBaseUrl",
    "workspace": "workspace",
    "hold": "holdMs",
    "holdms": "holdMs",
    "hold-ms": "holdMs",
    "language": "language",
    "lang": "language",
    "locale": "language",
}


class ConfigError(ValueError):
    pass


@dataclass(frozen=True)
class Config:
    connect: str
    listen_port: int
    public_base_url: str | None = None
    listen_host: str | None = None
    hold_ms: int = 45_000
    workspace: str | None = None
    language: str = DEFAULT_LANGUAGE

    def to_json(self) -> dict[str, Any]:
        return {
            "connect": self.connect,
            "listenHost": self.listen_host,
            "listenPort": self.listen_port,
            "publicBaseUrl": self.public_base_url,
            "holdMs": self.hold_ms,
            "workspace": self.workspace,
            "language": self.language,
        }


@dataclass(frozen=True)
class Endpoint:
    connect: str
    listen_host: str
    listen_port: int
    local_base_url: str
    public_base_url: str | None
    mcp_urls: tuple[str, ...]
    allowed_hosts: tuple[str, ...]
    allowed_origins: tuple[str, ...]


def config_dir(env: dict[str, str] | None = None) -> Path:
    source = os.environ if env is None else env
    override = source.get("GEMINI_HANDS_HOME") or source.get("GEMINI_SPACE_HOME")
    if override:
        return Path(override)
    home = Path(source.get("HOME") or str(Path.home()))
    hands = home / ".gemini-hands"
    space = home / ".gemini-space"
    if not hands.exists() and space.is_dir():
        try:
            space.rename(hands)
        except OSError:
            return space
    return hands


def config_path(env: dict[str, str] | None = None) -> Path:
    return config_dir(env) / "config.json"


def load_config(env: dict[str, str] | None = None) -> Config:
    path = config_path(env)
    if not path.exists():
        raise ConfigError(t("err.no_config", path=path))
    try:
        raw = json.loads(path.read_text(encoding="utf-8"))
    except json.JSONDecodeError as error:
        raise ConfigError(t("err.config_not_json", path=path)) from error
    if not isinstance(raw, dict):
        raise ConfigError(t("err.config_not_object", path=path))
    return parse_config(raw)


def parse_config(raw: dict[str, Any]) -> Config:
    connect = raw.get("connect", "local")
    if connect not in CONNECT_MODES:
        raise ConfigError(t("err.connect", modes=" / ".join(CONNECT_MODES), value=repr(connect)))

    port = raw.get("listenPort", DEFAULT_PORT)
    if isinstance(port, bool) or not isinstance(port, int) or not 1 <= port <= 65535:
        raise ConfigError(t("err.listen_port", value=repr(port)))

    listen_host = raw.get("listenHost")
    if listen_host is not None and (not isinstance(listen_host, str) or not listen_host.strip()):
        raise ConfigError(t("err.listen_host"))

    public = raw.get("publicBaseUrl")
    if public is not None and not isinstance(public, str):
        raise ConfigError(t("err.public_type"))
    public_base_url = normalize_public_base_url(public) if public else None

    hold_ms = raw.get("holdMs", 45_000)
    if isinstance(hold_ms, bool) or not isinstance(hold_ms, int) or not 500 <= hold_ms <= 55_000:
        raise ConfigError(t("err.hold_ms", value=repr(hold_ms)))

    if connect == "public" and public_base_url is None:
        raise ConfigError(t("err.public_needs_https"))
    if connect != "local" and public_base_url is not None and urlparse(public_base_url).scheme != "https":
        raise ConfigError(t("err.remote_https"))

    workspace_raw = raw.get("workspace", "~")
    if workspace_raw is None or workspace_raw == "":
        workspace_raw = "~"
    if not isinstance(workspace_raw, str):
        raise ConfigError(t("err.workspace_path"))
    workspace = str(expand_workspace(workspace_raw))

    language_raw = raw.get("language", DEFAULT_LANGUAGE)
    language = str(language_raw or DEFAULT_LANGUAGE).strip().lower()
    if language not in LANGUAGES:
        raise ConfigError(t("err.language", value=repr(language_raw)))

    return Config(
        connect=connect,
        listen_port=port,
        public_base_url=public_base_url,
        listen_host=listen_host.strip() if isinstance(listen_host, str) else None,
        hold_ms=hold_ms,
        workspace=workspace,
        language=language,
    )


def apply_updates(config: Config, updates: dict[str, Any]) -> Config:
    raw = config.to_json()
    connect_changed = updates.get("connect") not in {None, config.connect}
    raw.update(updates)
    if connect_changed and "publicBaseUrl" not in updates:
        raw["publicBaseUrl"] = None
    if raw.get("connect") == "local":
        raw["publicBaseUrl"] = None
    if raw.get("publicBaseUrl") == "":
        raw["publicBaseUrl"] = None
    if raw.get("listenHost") == "":
        raw["listenHost"] = None
    return parse_config(raw)


def parse_set_pairs(pairs: list[str]) -> dict[str, Any]:
    if (
        len(pairs) == 2
        and "=" not in pairs[0]
        and "=" not in pairs[1]
        and pairs[0].strip().lower() in CONFIG_SET_KEYS
    ):
        pairs = [f"{pairs[0]}={pairs[1]}"]
    updates: dict[str, Any] = {}
    for item in pairs:
        if "=" not in item:
            raise ConfigError(t("err.set_pair", value=repr(item)))
        key, _, value = item.partition("=")
        field = CONFIG_SET_KEYS.get(key.strip().lower())
        if field is None:
            known = ", ".join(sorted({alias for alias in ("connect", "port", "workspace", "public-url", "listen-host", "hold-ms", "language")}))
            raise ConfigError(t("err.unknown_key", key=repr(key), known=known))
        updates[field] = _coerce_set_value(field, value)
    return updates


def _coerce_set_value(field: str, value: str) -> Any:
    text = value.strip()
    if field in {"listenPort", "holdMs"}:
        try:
            return int(text)
        except ValueError as error:
            raise ConfigError(t("err.field_int", field=field, value=repr(value))) from error
    if field in {"publicBaseUrl", "listenHost"} and text == "":
        return None
    return text


def write_config(config: Config, env: dict[str, str] | None = None) -> Path:
    path = config_path(env)
    path.parent.mkdir(parents=True, mode=0o700, exist_ok=True)
    path.write_text(json.dumps(config.to_json(), indent=2, ensure_ascii=False) + "\n", encoding="utf-8")
    path.chmod(0o600)
    return path


def resolve_endpoint(config: Config) -> Endpoint:
    if config.connect == "public":
        listen_host = config.listen_host or "0.0.0.0"
    else:
        listen_host = config.listen_host or "127.0.0.1"

    local_base = f"http://127.0.0.1:{config.listen_port}"
    urls = [f"{local_base}/mcp"]
    if config.public_base_url:
        urls.append(f"{config.public_base_url}/mcp")

    hosts = {
        "localhost",
        "127.0.0.1",
        "::1",
        "localhost:*",
        "127.0.0.1:*",
        "[::1]:*",
    }
    if listen_host not in {"0.0.0.0", "::"}:
        hosts.add(listen_host)
        hosts.add(f"{listen_host}:*")

    origins = {
        "http://127.0.0.1:*",
        "http://localhost:*",
        "http://[::1]:*",
        "https://gemini.google.com",
    }
    if config.public_base_url:
        parsed = urlparse(config.public_base_url)
        hostname = parsed.hostname or ""
        hosts.add(hostname)
        hosts.add(f"{hostname}:*")
        origins.add(config.public_base_url)
        origins.add(f"{parsed.scheme}://{hostname}:*")

    return Endpoint(
        connect=config.connect,
        listen_host=listen_host,
        listen_port=config.listen_port,
        local_base_url=local_base,
        public_base_url=config.public_base_url,
        mcp_urls=tuple(urls),
        allowed_hosts=tuple(sorted(hosts)),
        allowed_origins=tuple(sorted(origins)),
    )


def expand_workspace(value: str, env: dict[str, str] | None = None) -> Path:
    source = os.environ if env is None else env
    text = value.strip() or "~"
    if text == "~":
        home = source.get("HOME") or str(Path.home())
        return Path(home).expanduser().resolve()
    expanded = os.path.expandvars(os.path.expanduser(text))
    path = Path(expanded)
    if not path.is_absolute():
        raise ConfigError(t("err.workspace_absolute"))
    return path.resolve()


def ensure_workspace(path: Path) -> Path:
    if path.exists() and not path.is_dir():
        raise ConfigError(t("err.workspace_not_dir", path=path))
    path.mkdir(parents=True, exist_ok=True)
    return path


def normalize_public_base_url(value: str) -> str:
    parsed = urlparse(value.strip())
    if parsed.scheme not in {"https", "http"} or not parsed.hostname:
        raise ConfigError(t("err.public_parse", value=value))
    if parsed.username or parsed.password or parsed.query or parsed.fragment:
        raise ConfigError(t("err.public_userinfo"))
    path = parsed.path.rstrip("/")
    if path not in {"", "/mcp"}:
        raise ConfigError(t("err.public_path"))
    host = parsed.hostname
    if ":" in host and not host.startswith("["):
        host = f"[{host}]"
    port = f":{parsed.port}" if parsed.port else ""
    return f"{parsed.scheme}://{host}{port}"
