from __future__ import annotations

import shutil

from gemini_hands.config import ConfigError, Endpoint, load_config, resolve_endpoint
from gemini_hands.i18n import apply_config_language, t
from gemini_hands.instance import find_running_server, format_live
from gemini_hands.setup_flow import client_lines, detect_public_url
from gemini_hands.tunnel import find_tailscale


def doctor_report(env: dict[str, str] | None = None) -> tuple[int, str]:
    try:
        config = load_config(env)
        apply_config_language(config.language, env)
        endpoint = resolve_endpoint(config)
    except ConfigError as error:
        return 1, str(error)

    lines = [
        t("doctor.connect", connect=endpoint.connect),
        *client_lines(config),
        t("doctor.stdio"),
        "  gemini-hands stdio",
        t("doctor.change"),
        t("doctor.password"),
    ]

    live = find_running_server(config)
    if live is not None:
        lines.append("")
        lines.append(format_live(live))

    notes, errors = tunnel_checks(endpoint)
    if notes or errors:
        lines.append("")
        lines.extend(notes)
        lines.extend(errors)
    return (1 if errors else 0), "\n".join(lines)


def tunnel_checks(endpoint: Endpoint) -> tuple[list[str], list[str]]:
    if endpoint.connect == "tailscale":
        if find_tailscale() is None:
            return [], [t("doctor.missing_tailscale", install=t("install.tailscale"))]
        notes = [t("doctor.funnel_auto")]
        found = detect_public_url("tailscale")
        if found:
            notes.append(t("doctor.funnel_current", url=found))
        else:
            notes.append(t("doctor.funnel_none"))
        return notes, []
    if endpoint.connect == "cloudflare":
        if endpoint.public_base_url and "trycloudflare.com" not in endpoint.public_base_url:
            return [t("doctor.named_host")], []
        note = t("doctor.trycloudflare")
        if shutil.which("cloudflared") is None:
            return [note], [t("doctor.missing_cloudflared", install=t("install.cloudflared"))]
        return [note], []
    if endpoint.connect == "public":
        return [t("doctor.public", host=endpoint.listen_host, port=endpoint.listen_port)], []
    return [], []
