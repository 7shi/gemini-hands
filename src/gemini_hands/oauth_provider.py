from __future__ import annotations

import contextlib
import html
import json
import os
import re
import secrets
import tempfile
import time
from dataclasses import dataclass
from pathlib import Path
from urllib.parse import urlencode, urlparse

from mcp.server.auth.provider import (
    AccessToken,
    AuthorizationCode,
    AuthorizationParams,
    AuthorizeError,
    OAuthAuthorizationServerProvider,
    RefreshToken,
    RegistrationError,
)
from gemini_hands.auth import secrets_match
from gemini_hands.i18n import t
from mcp.shared.auth import OAuthClientInformationFull, OAuthToken

ALLOWED_REDIRECT_HOSTS = {
    "gemini.google.com",
    "oauth-redirect.googleusercontent.com",
    "oauth-redirect-sandbox.googleusercontent.com",
    "oauth-redirect-test.googleusercontent.com",
    "localhost",
    "127.0.0.1",
    "::1",
}
_LOOPBACK_HOSTS = {"localhost", "127.0.0.1", "::1"}
_GOOGLE_REDIRECT_HOST = re.compile(r"^oauth-redirect(?:-[a-z0-9]+)?\.googleusercontent\.com$", re.I)
ACCESS_TTL = 60 * 60
REFRESH_TTL = 30 * 24 * 60 * 60
CODE_TTL = 5 * 60
PENDING_TTL = 10 * 60
MAX_CLIENTS = 256
MAX_PENDING = 256
MAX_TOKENS = 512
MAX_APPROVE_ATTEMPTS = 5


@dataclass
class _Grace:
    token: RefreshToken
    until: float


@dataclass
class _Pending:
    client: OAuthClientInformationFull
    params: AuthorizationParams
    expires_at: float
    attempts: int = 0


class OwnerOAuthProvider(OAuthAuthorizationServerProvider[AuthorizationCode, RefreshToken, AccessToken]):
    def __init__(
        self,
        owner_token: str,
        resource_urls: set[str],
        approval_base_url: str,
        grace_seconds: int = 300,
        state_path: Path | None = None,
    ) -> None:
        self.owner_token = owner_token
        self.resource_urls = resource_urls
        self.approval_base_url = approval_base_url.rstrip("/")
        self.grace_seconds = grace_seconds
        self.state_path = state_path
        self.clients: dict[str, OAuthClientInformationFull] = {}
        self.pending: dict[str, _Pending] = {}
        self.codes: dict[str, AuthorizationCode] = {}
        self.access_tokens: dict[str, AccessToken] = {}
        self.refresh_tokens: dict[str, RefreshToken] = {}
        self.grace: dict[str, _Grace] = {}
        self._load_state()

    async def get_client(self, client_id: str) -> OAuthClientInformationFull | None:
        return self.clients.get(client_id)

    async def register_client(self, client_info: OAuthClientInformationFull) -> None:
        if client_info.client_id is None:
            client_info.client_id = secrets.token_urlsafe(24)
        for uri in client_info.redirect_uris or []:
            if not redirect_allowed(str(uri)):
                raise RegistrationError("invalid_redirect_uri", f"Redirect host is not allowed: {uri}")
        if client_info.client_id not in self.clients and len(self.clients) >= MAX_CLIENTS:
            self._prune_pending()
            self._prune_codes()
            self._prune_tokens()
            if not self._evict_idle_client():
                raise RegistrationError("invalid_client_metadata", "Client registration limit reached")
        self.clients[client_info.client_id] = client_info
        self._save_state()

    async def authorize(self, client: OAuthClientInformationFull, params: AuthorizationParams) -> str:
        if not redirect_allowed(str(params.redirect_uri)):
            raise AuthorizeError("invalid_request", "Redirect host is not allowed")
        if params.resource and params.resource not in self.resource_urls:
            raise AuthorizeError("invalid_target", "Unknown OAuth resource")
        self._prune_pending()
        if len(self.pending) >= MAX_PENDING:
            raise AuthorizeError(
                "temporarily_unavailable",
                "Too many pending authorization requests; try again later",
            )
        txn = secrets.token_urlsafe(24)
        self.pending[txn] = _Pending(client=client, params=params, expires_at=time.time() + PENDING_TTL)
        return f"{self.approval_base_url}/oauth/approve?txn={txn}"

    def approval_page(self, txn: str, error: str | None = None) -> str:
        self._prune_pending()
        pending = self.pending.get(txn)
        if pending is None:
            return f"<p>{_escape(t('oauth.expired'))}</p>"
        client_label = pending.client.client_name or pending.client.client_id or "Unknown client"
        redirect_label = str(pending.params.redirect_uri)
        scope_label = " ".join(pending.params.scopes or ["gemini-hands"])
        message = f"<p>{_escape(error)}</p>" if error else ""
        return f"""<!doctype html>
<meta charset="utf-8">
<title>{_escape(t("oauth.title"))}</title>
<main>
  <h1>{_escape(t("oauth.title"))}</h1>
  {message}
  <dl>
    <dt>Client</dt><dd><code>{_escape(client_label)}</code></dd>
    <dt>Redirect</dt><dd><code>{_escape(redirect_label)}</code></dd>
    <dt>Scopes</dt><dd><code>{_escape(scope_label)}</code></dd>
  </dl>
  <p>{_escape(t("oauth.hint"))} <code>gemini-hands password</code></p>
  <form method="post">
    <input type="hidden" name="txn" value="{_escape(txn)}">
    <label>{_escape(t("oauth.password"))} <input name="owner_token" type="password" autofocus required></label>
    <button type="submit">{_escape(t("oauth.approve"))}</button>
  </form>
</main>"""

    def approve(self, txn: str, password: str) -> str:
        self._prune_pending()
        pending = self.pending.get(txn)
        if pending is None:
            raise AuthorizeError("invalid_request", "Unknown approval request")
        if not secrets_match(password, self.owner_token):
            pending.attempts += 1
            if pending.attempts >= MAX_APPROVE_ATTEMPTS:
                del self.pending[txn]
                raise AuthorizeError("access_denied", "Too many failed attempts; start authorization again")
            raise AuthorizeError("access_denied", "The owner password was not accepted")
        client, params = pending.client, pending.params
        del self.pending[txn]
        self._prune_codes()
        code = secrets.token_urlsafe(32)
        self.codes[code] = AuthorizationCode(
            code=code,
            scopes=params.scopes or ["gemini-hands"],
            expires_at=time.time() + CODE_TTL,
            client_id=client.client_id or "",
            code_challenge=params.code_challenge,
            redirect_uri=params.redirect_uri,
            redirect_uri_provided_explicitly=params.redirect_uri_provided_explicitly,
            resource=params.resource,
            subject="owner",
        )
        query = {"code": code}
        if params.state:
            query["state"] = params.state
        separator = "&" if urlparse(str(params.redirect_uri)).query else "?"
        return f"{params.redirect_uri}{separator}{urlencode(query)}"

    async def load_authorization_code(
        self, client: OAuthClientInformationFull, authorization_code: str
    ) -> AuthorizationCode | None:
        found = self.codes.get(authorization_code)
        if found is None:
            return None
        if found.expires_at < time.time():
            self.codes.pop(authorization_code, None)
            return None
        if found.client_id != client.client_id:
            return None
        return found

    async def exchange_authorization_code(
        self, client: OAuthClientInformationFull, authorization_code: AuthorizationCode
    ) -> OAuthToken:
        self.codes.pop(authorization_code.code, None)
        return self._issue(client.client_id or authorization_code.client_id, authorization_code.scopes, authorization_code.resource)

    async def load_refresh_token(self, client: OAuthClientInformationFull, refresh_token: str) -> RefreshToken | None:
        self._drop_expired_grace()
        found = self.refresh_tokens.get(refresh_token)
        if found is None:
            previous = self.grace.get(refresh_token)
            if previous is None or previous.until < time.time():
                return None
            found = previous.token
        if found.client_id != client.client_id:
            return None
        if found.expires_at is not None and found.expires_at < int(time.time()):
            self.refresh_tokens.pop(refresh_token, None)
            self.grace.pop(refresh_token, None)
            return None
        return found

    async def exchange_refresh_token(
        self,
        client: OAuthClientInformationFull,
        refresh_token: RefreshToken,
        scopes: list[str],
    ) -> OAuthToken:
        now = time.time()
        existing = self.grace.get(refresh_token.token)
        until = existing.until if existing else now + self.grace_seconds
        self.refresh_tokens.pop(refresh_token.token, None)
        self.grace[refresh_token.token] = _Grace(refresh_token, until)
        return self._issue(client.client_id or refresh_token.client_id, scopes or refresh_token.scopes, refresh_token.resource)

    async def load_access_token(self, token: str) -> AccessToken | None:
        found = self.access_tokens.get(token)
        if found is None:
            return None
        if found.expires_at is not None and found.expires_at < int(time.time()):
            self.access_tokens.pop(token, None)
            return None
        return found

    async def revoke_token(self, token: AccessToken | RefreshToken) -> None:
        if isinstance(token, AccessToken):
            self.access_tokens.pop(token.token, None)
        else:
            self.refresh_tokens.pop(token.token, None)
            self.grace.pop(token.token, None)
        self._save_state()

    def _issue(self, client_id: str, scopes: list[str], resource: str | None) -> OAuthToken:
        self._prune_tokens()
        access = secrets.token_urlsafe(32)
        refresh = secrets.token_urlsafe(32)
        now = int(time.time())
        self.access_tokens[access] = AccessToken(
            token=access,
            client_id=client_id,
            scopes=scopes,
            expires_at=now + ACCESS_TTL,
            resource=resource,
            subject="owner",
        )
        self.refresh_tokens[refresh] = RefreshToken(
            token=refresh,
            client_id=client_id,
            scopes=scopes,
            expires_at=now + REFRESH_TTL,
            resource=resource,
            subject="owner",
        )
        self._save_state()
        return OAuthToken(
            access_token=access,
            token_type="Bearer",
            expires_in=ACCESS_TTL,
            scope=" ".join(scopes),
            refresh_token=refresh,
        )

    def _evict_idle_client(self) -> bool:
        """Drop the oldest client that has no active tokens, codes, or pending approvals."""
        active = {
            *(item.client_id for item in self.access_tokens.values()),
            *(item.client_id for item in self.refresh_tokens.values()),
            *(item.token.client_id for item in self.grace.values()),
            *(item.client_id for item in self.codes.values()),
            *(item.client.client_id for item in self.pending.values() if item.client.client_id),
        }
        for client_id in list(self.clients):
            if client_id not in active:
                del self.clients[client_id]
                return True
        return False

    def _prune_pending(self) -> None:
        now = time.time()
        expired = [key for key, item in self.pending.items() if item.expires_at < now]
        for key in expired:
            del self.pending[key]

    def _prune_codes(self) -> None:
        now = time.time()
        expired = [key for key, item in self.codes.items() if item.expires_at < now]
        for key in expired:
            del self.codes[key]

    def _prune_tokens(self) -> None:
        now = int(time.time())
        for store in (self.access_tokens, self.refresh_tokens):
            expired = [key for key, item in store.items() if item.expires_at is not None and item.expires_at < now]
            for key in expired:
                del store[key]
            while len(store) >= MAX_TOKENS:
                oldest = next(iter(store))
                del store[oldest]
        self._drop_expired_grace()

    def _drop_expired_grace(self) -> None:
        now = time.time()
        expired = [key for key, item in self.grace.items() if item.until < now]
        for key in expired:
            del self.grace[key]

    def _load_state(self) -> None:
        if self.state_path is None or not self.state_path.exists():
            return
        try:
            raw = json.loads(self.state_path.read_text(encoding="utf-8"))
        except (OSError, json.JSONDecodeError):
            return
        if not isinstance(raw, dict):
            return
        now = int(time.time())
        for cid, data in (raw.get("clients") or {}).items():
            try:
                client = OAuthClientInformationFull.model_validate(data)
            except Exception:  # noqa: BLE001
                continue
            self.clients[str(cid)] = client
        for tok, data in (raw.get("access_tokens") or {}).items():
            try:
                access = AccessToken.model_validate(data)
            except Exception:  # noqa: BLE001
                continue
            if access.expires_at is None or access.expires_at >= now:
                self.access_tokens[str(tok)] = access
        for tok, data in (raw.get("refresh_tokens") or {}).items():
            try:
                refresh = RefreshToken.model_validate(data)
            except Exception:  # noqa: BLE001
                continue
            if refresh.expires_at is None or refresh.expires_at >= now:
                self.refresh_tokens[str(tok)] = refresh

    def _save_state(self) -> None:
        if self.state_path is None:
            return
        payload = {
            "clients": {cid: c.model_dump(mode="json") for cid, c in self.clients.items()},
            "access_tokens": {tok: a.model_dump(mode="json") for tok, a in self.access_tokens.items()},
            "refresh_tokens": {tok: r.model_dump(mode="json") for tok, r in self.refresh_tokens.items()},
        }
        self.state_path.parent.mkdir(parents=True, mode=0o700, exist_ok=True)
        fd, temp = tempfile.mkstemp(prefix=f".{self.state_path.name}.", suffix=".tmp", dir=self.state_path.parent)
        try:
            os.chmod(temp, 0o600)
            with os.fdopen(fd, "w", encoding="utf-8") as handle:
                json.dump(payload, handle, indent=2)
                handle.write("\n")
                handle.flush()
                os.fsync(handle.fileno())
            os.replace(temp, self.state_path)
        except BaseException:
            with contextlib.suppress(OSError):
                os.unlink(temp)
            raise


def redirect_allowed(uri: str) -> bool:
    parsed = urlparse(uri)
    host = (parsed.hostname or "").lower()
    if not host:
        return False
    if host in _LOOPBACK_HOSTS:
        return parsed.scheme in {"http", "https"}
    if parsed.scheme != "https":
        return False
    if host in ALLOWED_REDIRECT_HOSTS:
        return True
    return bool(_GOOGLE_REDIRECT_HOST.match(host))


def _escape(value: str) -> str:
    return html.escape(value, quote=True)
