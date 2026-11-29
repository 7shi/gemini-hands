from __future__ import annotations

import re
import secrets
import time
from dataclasses import dataclass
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
_GOOGLE_REDIRECT_HOST = re.compile(r"^oauth-redirect(?:-[a-z0-9]+)?\.googleusercontent\.com$", re.I)
ACCESS_TTL = 60 * 60
REFRESH_TTL = 30 * 24 * 60 * 60
CODE_TTL = 5 * 60


@dataclass
class _Grace:
    token: RefreshToken
    until: float


class OwnerOAuthProvider(OAuthAuthorizationServerProvider[AuthorizationCode, RefreshToken, AccessToken]):
    def __init__(self, owner_token: str, resource_urls: set[str], approval_base_url: str, grace_seconds: int = 300) -> None:
        self.owner_token = owner_token
        self.resource_urls = resource_urls
        self.approval_base_url = approval_base_url.rstrip("/")
        self.grace_seconds = grace_seconds
        self.clients: dict[str, OAuthClientInformationFull] = {}
        self.pending: dict[str, tuple[OAuthClientInformationFull, AuthorizationParams]] = {}
        self.codes: dict[str, AuthorizationCode] = {}
        self.access_tokens: dict[str, AccessToken] = {}
        self.refresh_tokens: dict[str, RefreshToken] = {}
        self.grace: dict[str, _Grace] = {}

    async def get_client(self, client_id: str) -> OAuthClientInformationFull | None:
        return self.clients.get(client_id)

    async def register_client(self, client_info: OAuthClientInformationFull) -> None:
        if client_info.client_id is None:
            client_info.client_id = secrets.token_urlsafe(24)
        for uri in client_info.redirect_uris or []:
            if not redirect_allowed(str(uri)):
                raise RegistrationError("invalid_redirect_uri", f"Redirect host is not allowed: {uri}")
        self.clients[client_info.client_id] = client_info

    async def authorize(self, client: OAuthClientInformationFull, params: AuthorizationParams) -> str:
        if not redirect_allowed(str(params.redirect_uri)):
            raise AuthorizeError("invalid_request", "Redirect host is not allowed")
        if params.resource and params.resource not in self.resource_urls:
            raise AuthorizeError("invalid_target", "Unknown OAuth resource")
        txn = secrets.token_urlsafe(24)
        self.pending[txn] = (client, params)
        return f"{self.approval_base_url}/oauth/approve?txn={txn}"

    def approval_page(self, txn: str, error: str | None = None) -> str:
        if txn not in self.pending:
            return f"<p>{_escape(t('oauth.expired'))}</p>"
        message = f"<p>{_escape(error)}</p>" if error else ""
        return f"""<!doctype html>
<meta charset="utf-8">
<title>{_escape(t("oauth.title"))}</title>
<main>
  <h1>{_escape(t("oauth.title"))}</h1>
  {message}
  <p>{_escape(t("oauth.hint"))} <code>gemini-hands password</code></p>
  <form method="post">
    <input type="hidden" name="txn" value="{_escape(txn)}">
    <label>{_escape(t("oauth.password"))} <input name="owner_token" type="password" autofocus required></label>
    <button type="submit">{_escape(t("oauth.approve"))}</button>
  </form>
</main>"""

    def approve(self, txn: str, password: str) -> str:
        pending = self.pending.get(txn)
        if pending is None:
            raise AuthorizeError("invalid_request", "Unknown approval request")
        if not secrets_match(password, self.owner_token):
            raise AuthorizeError("access_denied", "The owner password was not accepted")
        client, params = pending
        del self.pending[txn]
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
        if found is None or found.client_id != client.client_id or found.expires_at < time.time():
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

    def _issue(self, client_id: str, scopes: list[str], resource: str | None) -> OAuthToken:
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
        return OAuthToken(
            access_token=access,
            token_type="Bearer",
            expires_in=ACCESS_TTL,
            scope=" ".join(scopes),
            refresh_token=refresh,
        )

    def _drop_expired_grace(self) -> None:
        now = time.time()
        expired = [key for key, item in self.grace.items() if item.until < now]
        for key in expired:
            del self.grace[key]


def redirect_allowed(uri: str) -> bool:
    parsed = urlparse(uri)
    host = (parsed.hostname or "").lower()
    if not host:
        return False
    if parsed.scheme != "https" and host not in {"localhost", "127.0.0.1", "::1"}:
        return False
    if host in ALLOWED_REDIRECT_HOSTS:
        return True
    return bool(_GOOGLE_REDIRECT_HOST.match(host))


def _escape(value: str) -> str:
    return (
        value.replace("&", "&amp;")
        .replace("<", "&lt;")
        .replace(">", "&gt;")
        .replace('"', "&quot;")
    )


