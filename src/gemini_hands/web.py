from __future__ import annotations

import html
import secrets
import time

from gemini_hands.auth import secrets_match
from gemini_hands.i18n import t
from mcp.server.mcpserver.server import MCPServer
from starlette.requests import Request
from starlette.responses import HTMLResponse, RedirectResponse, Response

from gemini_hands.runtime import Runtime

COOKIE = "gemini_hands_web"
SESSION_TTL = 12 * 60 * 60
MAX_SESSIONS = 64
MAX_LOGIN_FAILURES = 10
LOGIN_WINDOW_SECONDS = 60.0
MAX_TRACKED_CLIENTS = 256


class WebGate:
    def __init__(self, owner_token: str, runtime: Runtime) -> None:
        self.owner_token = owner_token
        self.runtime = runtime
        self.sessions: dict[str, float] = {}
        self._failures: dict[str, list[float]] = {}

    def allow(self, request: Request) -> bool:
        token = _cookie(request.headers.get("cookie"), COOKIE)
        if not token:
            return False
        expires = self.sessions.get(token)
        if expires is None or expires < time.time():
            self.sessions.pop(token, None)
            return False
        return True

    def is_throttled(self, client_key: str) -> bool:
        now = time.monotonic()
        cutoff = now - LOGIN_WINDOW_SECONDS
        recent = [stamp for stamp in self._failures.get(client_key, []) if stamp >= cutoff]
        if recent:
            self._failures[client_key] = recent
        else:
            self._failures.pop(client_key, None)
        return len(recent) >= MAX_LOGIN_FAILURES

    def record_failure(self, client_key: str) -> None:
        now = time.monotonic()
        cutoff = now - LOGIN_WINDOW_SECONDS
        if client_key not in self._failures and len(self._failures) >= MAX_TRACKED_CLIENTS:
            stale = [
                key
                for key, stamps in self._failures.items()
                if not any(stamp >= cutoff for stamp in stamps)
            ]
            for key in stale:
                del self._failures[key]
            while len(self._failures) >= MAX_TRACKED_CLIENTS:
                oldest = next(iter(self._failures))
                del self._failures[oldest]
        recent = [stamp for stamp in self._failures.get(client_key, []) if stamp >= cutoff]
        recent.append(now)
        self._failures[client_key] = recent

    def clear_failures(self, client_key: str) -> None:
        self._failures.pop(client_key, None)

    def issue_session(self) -> str:
        now = time.time()
        expired = [key for key, exp in self.sessions.items() if exp < now]
        for key in expired:
            del self.sessions[key]
        while len(self.sessions) >= MAX_SESSIONS:
            oldest = next(iter(self.sessions))
            del self.sessions[oldest]
        token = secrets.token_urlsafe(24)
        self.sessions[token] = now + SESSION_TTL
        return token


def mount_web(server: MCPServer, gate: WebGate, *, secure: bool = False) -> None:
    @server.custom_route("/web/login", methods=["GET", "POST"])
    async def login(request: Request) -> Response:
        error = None
        status = 200
        if request.method == "POST":
            client_key = _client_key(request)
            if gate.is_throttled(client_key):
                error = "Too many failed login attempts. Try again in a minute."
                status = 429
            else:
                form = await request.form()
                password = str(form.get("owner_token", ""))
                if secrets_match(password, gate.owner_token):
                    gate.clear_failures(client_key)
                    token = gate.issue_session()
                    response = RedirectResponse("/web", status_code=303)
                    response.set_cookie(
                        COOKIE,
                        token,
                        httponly=True,
                        secure=secure,
                        samesite="lax",
                        path="/web",
                    )
                    return response
                gate.record_failure(client_key)
                error = t("web.bad_password")
                status = 401
        message = f"<p>{_esc(error)}</p>" if error else ""
        return HTMLResponse(
            "<!doctype html><meta charset=utf-8><title>Gemini Hands</title>"
            f"<main><h1>Gemini Hands</h1>{message}"
            f"<p>{_esc(t('web.hint'))} <code>gemini-hands password</code></p>"
            f'<form method="post"><label>{_esc(t("web.password"))} <input name="owner_token" type="password" autofocus required></label>'
            f"<button>{_esc(t('web.enter'))}</button></form></main>",
            status_code=status,
        )

    @server.custom_route("/web", methods=["GET"])
    async def page(request: Request) -> Response:
        if not gate.allow(request):
            return RedirectResponse("/web/login", status_code=303)
        rows = []
        for call in reversed(gate.runtime.activity):
            mark = t("web.error") if call.is_error else t("web.ok")
            rows.append(
                f"<tr><td>{_esc(call.at)}</td><td>{_esc(call.session_id[:12])}</td>"
                f"<td>{_esc(call.tool)}</td><td><pre>{_esc(call.args)}</pre></td>"
                f"<td>{_esc(mark)}</td><td><pre>{_esc(call.output)}</pre></td></tr>"
            )
        approvals = []
        for item in gate.runtime.pending_approvals():
            approvals.append(
                "<div style='margin:8px 0;padding:8px;border:1px solid #d99;background:#fff8f8'>"
                f"<strong>{_esc(item.approval_id)}</strong> ({_esc(item.session_id[:12])}) — {_esc(item.reason)}"
                f"<pre style='margin:6px 0'>{_esc(item.command)}</pre>"
                f"<form method='post' action='/web/approve' style='display:inline;margin-right:8px'>"
                f"<input type='hidden' name='approval_id' value='{_esc(item.approval_id)}'>"
                f"<button>{_esc(t('web.approve'))}</button></form>"
                f"<form method='post' action='/web/deny' style='display:inline'>"
                f"<input type='hidden' name='approval_id' value='{_esc(item.approval_id)}'>"
                f"<button>{_esc(t('web.deny'))}</button></form></div>"
            )
        kills = []
        for task in gate.runtime.running_tasks():
            kills.append(
                f"<form method='post' action='/web/kill'><input type='hidden' name='task_id' value='{_esc(task.task_id)}'>"
                f"<button>{_esc(t('web.stop', task=task.task_id))}</button> {_esc(task.command)}</form>"
            )
        body = "".join(rows) or f"<tr><td colspan=6>{_esc(t('web.empty'))}</td></tr>"
        pending_html = (
            f"<h2>{_esc(t('web.approvals'))}</h2>" + "".join(approvals)
            if approvals
            else f"<p>{_esc(t('web.no_approvals'))}</p>"
        )
        running = "".join(kills) or f"<p>{_esc(t('web.idle'))}</p>"
        return HTMLResponse(
            "<!doctype html><meta charset=utf-8><title>Gemini Hands</title>"
            "<style>body{font:14px sans-serif;margin:24px}table{border-collapse:collapse;width:100%}"
            "td,th{border-bottom:1px solid #ddd;text-align:left;vertical-align:top;padding:6px}"
            "pre{white-space:pre-wrap;margin:0;word-break:break-word}</style>"
            f"<h1>{_esc(t('web.title'))}</h1>{pending_html}{running}"
            f"<table><tr><th>{_esc(t('web.time'))}</th><th>{_esc(t('web.session'))}</th>"
            f"<th>{_esc(t('web.tool'))}</th><th>{_esc(t('web.args'))}</th>"
            f"<th>{_esc(t('web.result'))}</th>"
            f"<th>{_esc(t('web.output'))}</th></tr>{body}</table>"
        )

    @server.custom_route("/web/approve", methods=["POST"])
    async def approve_command(request: Request) -> Response:
        if not gate.allow(request):
            return RedirectResponse("/web/login", status_code=303)
        form = await request.form()
        approval_id = str(form.get("approval_id", ""))
        gate.runtime.decide_approval(approval_id, approve=True)
        return RedirectResponse("/web", status_code=303)

    @server.custom_route("/web/deny", methods=["POST"])
    async def deny_command(request: Request) -> Response:
        if not gate.allow(request):
            return RedirectResponse("/web/login", status_code=303)
        form = await request.form()
        approval_id = str(form.get("approval_id", ""))
        gate.runtime.decide_approval(approval_id, approve=False)
        return RedirectResponse("/web", status_code=303)

    @server.custom_route("/web/kill", methods=["POST"])
    async def kill(request: Request) -> Response:
        if not gate.allow(request):
            return RedirectResponse("/web/login", status_code=303)
        form = await request.form()
        task_id = str(form.get("task_id", ""))
        for task in gate.runtime.running_tasks():
            if task.task_id == task_id:
                gate.runtime.kill_task(task)
                break
        return RedirectResponse("/web", status_code=303)


def mount_approval(server: MCPServer, provider: object) -> None:
    from gemini_hands.oauth_provider import AuthorizeError, OwnerOAuthProvider

    if not isinstance(provider, OwnerOAuthProvider):
        return

    @server.custom_route("/oauth/approve", methods=["GET", "POST"])
    async def approve(request: Request) -> Response:
        if request.method == "GET":
            txn = request.query_params.get("txn", "")
            return HTMLResponse(provider.approval_page(txn))
        form = await request.form()
        txn = str(form.get("txn", ""))
        password = str(form.get("owner_token", ""))
        try:
            target = provider.approve(txn, password)
        except AuthorizeError as error:
            return HTMLResponse(provider.approval_page(txn, error.error_description), status_code=401)
        return RedirectResponse(target, status_code=303)


def _cookie(header: str | None, name: str) -> str | None:
    if not header:
        return None
    for part in header.split(";"):
        key, _, value = part.strip().partition("=")
        if key == name:
            return value
    return None


def _client_key(request: Request) -> str:
    host = request.client.host if request.client else "unknown"
    if host in {"127.0.0.1", "::1", "testclient"}:
        cf_ip = (request.headers.get("cf-connecting-ip") or "").strip()
        if cf_ip:
            return cf_ip
        forwarded = (request.headers.get("x-forwarded-for") or "").strip()
        if forwarded:
            last = forwarded.split(",")[-1].strip()
            if last:
                return last
    return host


def _esc(value: str) -> str:
    return html.escape(value, quote=True)
