"""Startup banners and the ``mcpServers`` JSON printed when a server starts."""

from __future__ import annotations

import json
import os
import sys
from pathlib import Path

from gemini_hands.config import config_dir
from gemini_hands.i18n import t

DEFAULT_HOLD_MS = 45_000


def default_audit_path() -> str:
    return str(config_dir() / "audit.jsonl")


def resolve_audit_log(flag_path: str, disable: bool) -> str:
    """Return the JSONL path, or ``""`` when audit logging is off.

    ``--no-audit-log`` wins. Otherwise the flag, then ``GEMINI_HANDS_AUDIT_LOG``
    (``off`` / ``none`` / ``false`` / ``0`` disable it), then
    ``~/.gemini-hands/audit.jsonl``.
    """
    if disable:
        return ""
    value = (flag_path or "").strip()
    if not value:
        value = os.environ.get("GEMINI_HANDS_AUDIT_LOG", "").strip()
    if value:
        if value.lower() in {"off", "none", "false", "0"}:
            return ""
        return value
    return default_audit_path()


def resolved_command() -> str:
    argv0 = sys.argv[0] if sys.argv else ""
    name = Path(argv0).name
    if name.startswith("gemini-hands"):
        path = Path(argv0)
        if path.is_file():
            return str(path.resolve())
        return argv0 or "gemini-hands"
    return "gemini-hands"


def resolve_sandbox_ro(flag_values: list[str] | tuple[str, ...] | None) -> list[str]:
    merged: list[str] = []
    env_val = os.environ.get("GEMINI_HANDS_SANDBOX_RO", "").strip()
    if env_val:
        for item in env_val.split(os.pathsep):
            cleaned = item.strip()
            if cleaned:
                merged.append(cleaned)
    for item in flag_values or ():
        cleaned = item.strip()
        if cleaned:
            merged.append(cleaned)
    return merged


def stdio_mcp_config(
    *,
    command: str,
    workspace: str,
    hold_ms: int = 0,
    audit_path: str = "",
    disable_audit: bool = False,
    disable_sandbox: bool = False,
    sandbox_ro: list[str] | tuple[str, ...] = (),
) -> str:
    cmd = command.strip() or "gemini-hands"
    args = ["stdio", "--workspace", workspace]
    if hold_ms and hold_ms != DEFAULT_HOLD_MS:
        args.extend(["--hold-ms", str(hold_ms)])
    default_audit = default_audit_path()
    if disable_audit:
        args.append("--no-audit-log")
    elif audit_path and audit_path != default_audit:
        args.extend(["--audit-log", audit_path])
    if disable_sandbox:
        args.append("--no-sandbox")
    else:
        for ro in sandbox_ro:
            cleaned = ro.strip()
            if cleaned:
                args.extend(["--sandbox-ro", cleaned])
    payload = {"mcpServers": {"gemini-hands": {"command": cmd, "args": args}}}
    return _pretty(payload)


def http_mcp_config(mcp_url: str) -> str:
    payload = {"mcpServers": {"gemini-hands": {"url": mcp_url}}}
    return _pretty(payload)


def format_stdio_startup(
    *,
    command: str,
    workspace: str,
    hold_ms: int,
    audit_path: str,
    disable_audit: bool,
    disable_sandbox: bool,
    sandbox_mode: str,
    sandbox_ro: list[str] | tuple[str, ...] = (),
) -> str:
    audit_label = audit_path or "disabled"
    mode = sandbox_mode or "none"
    lines = [
        t("cli.stdio_started"),
        f"Workspace: {workspace}",
        f"Sandbox:   {mode}",
    ]
    if sandbox_ro:
        lines.append(f"Sandbox RO: {', '.join(sandbox_ro)}")
    lines.extend([
        f"Audit log: {audit_label}",
        "MCP service config (mcpServers):",
        stdio_mcp_config(
            command=command,
            workspace=workspace,
            hold_ms=hold_ms,
            audit_path=audit_path,
            disable_audit=disable_audit,
            disable_sandbox=disable_sandbox,
            sandbox_ro=sandbox_ro,
        ),
    ])
    return "\n".join(lines)


def format_http_startup(
    workspace: str,
    sandbox_mode: str,
    audit_path: str,
    mcp_url: str,
    sandbox_ro: list[str] | tuple[str, ...] = (),
) -> str:
    audit_label = audit_path or "disabled"
    mode = sandbox_mode or "none"
    lines = [
        f"Workspace: {workspace}",
        f"Sandbox:   {mode}",
    ]
    if sandbox_ro:
        lines.append(f"Sandbox RO: {', '.join(sandbox_ro)}")
    lines.extend([
        f"Audit log: {audit_label}",
        "MCP service config (mcpServers):",
        http_mcp_config(mcp_url),
    ])
    return "\n".join(lines)


def _pretty(payload: object) -> str:
    return json.dumps(payload, indent=2, ensure_ascii=False)
