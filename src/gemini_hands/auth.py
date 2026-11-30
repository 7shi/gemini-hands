from __future__ import annotations

import contextlib
import hashlib
import hmac
import json
import os
import secrets
import shutil
import subprocess
import tempfile
from pathlib import Path

from gemini_hands.config import ConfigError, config_dir


def auth_path(env: dict[str, str] | None = None) -> Path:
    return config_dir(env) / "auth.json"


def ensure_owner_token(env: dict[str, str] | None = None) -> tuple[str, bool]:
    path = auth_path(env)
    if path.exists():
        try:
            raw = json.loads(path.read_text(encoding="utf-8"))
        except json.JSONDecodeError as error:
            raise ConfigError(f"Auth file is not valid JSON: {path}") from error
        if not isinstance(raw, dict):
            raise ConfigError(f"Auth file must be a JSON object: {path}")
        token = str(raw.get("ownerToken", "")).strip()
        if len(token) >= 16:
            return token, False
    token = secrets.token_urlsafe(24)
    path.parent.mkdir(parents=True, mode=0o700, exist_ok=True)
    _write_secret_file(path, json.dumps({"ownerToken": token}, indent=2) + "\n")
    return token, True


def _write_secret_file(path: Path, text: str) -> None:
    fd, temp = tempfile.mkstemp(prefix=f".{path.name}.", suffix=".tmp", dir=path.parent)
    try:
        os.chmod(temp, 0o600)
        with os.fdopen(fd, "w", encoding="utf-8") as handle:
            handle.write(text)
            handle.flush()
            os.fsync(handle.fileno())
        os.replace(temp, path)
    except BaseException:
        with contextlib.suppress(OSError):
            os.unlink(temp)
        raise


def load_owner_token(env: dict[str, str] | None = None) -> str:
    token, _created = ensure_owner_token(env)
    return token


def secrets_match(provided: str, expected: str) -> bool:
    left = hashlib.sha256(provided.encode()).digest()
    right = hashlib.sha256(expected.encode()).digest()
    return hmac.compare_digest(left, right)


def copy_to_clipboard(text: str) -> bool:
    for argv in (
        ["pbcopy"],
        ["wl-copy"],
        ["xclip", "-selection", "clipboard"],
        ["clip"],
    ):
        if shutil.which(argv[0]) is None:
            continue
        try:
            completed = subprocess.run(
                argv,
                input=text,
                text=True,
                check=False,
                timeout=2,
                capture_output=True,
            )
        except (OSError, subprocess.TimeoutExpired):
            continue
        if completed.returncode == 0:
            return True
    return False
