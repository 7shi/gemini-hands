from __future__ import annotations

import asyncio
import base64
import hashlib
import os
import tempfile
import unittest
from urllib.parse import parse_qs, urlparse

from mcp.server.transport_security import TransportSecurityMiddleware, TransportSecuritySettings
from starlette.requests import Request
from starlette.testclient import TestClient

from gemini_hands.auth import load_owner_token
from gemini_hands.config import parse_config, resolve_endpoint
from gemini_hands.server import http_app
from gemini_hands.token_auth import basic_authorization, merge_basic_client

REDIRECT = "https://oauth-redirect.googleusercontent.com/r/user_bound_custom-mcp"


class TokenClientAuthTests(unittest.TestCase):
    def setUp(self) -> None:
        self.home = tempfile.TemporaryDirectory()
        self.work = tempfile.TemporaryDirectory()
        self.addCleanup(self.home.cleanup)
        self.addCleanup(self.work.cleanup)
        os.environ["GEMINI_HANDS_HOME"] = self.home.name
        self.addCleanup(os.environ.pop, "GEMINI_HANDS_HOME", None)
        config = parse_config(
            {
                "connect": "cloudflare",
                "listenPort": 7676,
                "publicBaseUrl": "https://space.example.com",
                "workspace": self.work.name,
            }
        )
        app, _endpoint, _runtime = http_app(config)
        self.client = TestClient(app, base_url="https://space.example.com", follow_redirects=False)
        self.owner = load_owner_token({"GEMINI_HANDS_HOME": self.home.name})

    def test_basic_header_fills_a_missing_form_client(self) -> None:
        body = b"grant_type=authorization_code&code=abc&code_verifier=verifier-1"
        header = basic_authorization("app", "p@ss word")
        merged = merge_basic_client(body, "application/x-www-form-urlencoded; charset=UTF-8", header)
        fields = dict(parse_qs(merged.decode()))
        self.assertEqual(fields["client_id"], ["app"])
        self.assertEqual(fields["client_secret"], ["p@ss word"])
        self.assertEqual(fields["code"], ["abc"])

    def test_confidential_clients_accept_basic_for_code_and_refresh(self) -> None:
        for method in ("client_secret_basic", "client_secret_post"):
            with self.subTest(method=method):
                client_id, secret = self._register(method)
                issued = self._exchange(client_id, secret, basic=True)
                self._refresh(client_id, secret, issued["refresh_token"], basic=True)

    def test_form_body_for_post_and_public_clients(self) -> None:
        client_id, secret = self._register("client_secret_post")
        issued = self._exchange(client_id, secret, basic=False)
        self._refresh(client_id, secret, issued["refresh_token"], basic=False)

        public_id, _secret = self._register("none")
        issued = self._exchange(public_id, "", basic=False)
        self._refresh(public_id, "", issued["refresh_token"], basic=True)

    def test_basic_method_still_requires_the_header(self) -> None:
        # The SDK rejects a client_secret_basic client that authenticates only
        # in the form. The middleware must not weaken that check.
        client_id, secret = self._register("client_secret_basic")
        code = self._approve(client_id)
        response = self.client.post(
            "/token",
            data={
                "grant_type": "authorization_code",
                "code": code,
                "code_verifier": "verifier-1",
                "redirect_uri": REDIRECT,
                "client_id": client_id,
                "client_secret": secret,
            },
        )
        self.assertEqual(response.status_code, 401)
        self.assertEqual(response.json()["error"], "invalid_client")

    def test_wrong_secret_is_rejected(self) -> None:
        client_id, _secret = self._register("client_secret_post")
        code = self._approve(client_id)
        response = self.client.post(
            "/token",
            data={
                "grant_type": "authorization_code",
                "code": code,
                "code_verifier": "verifier-1",
                "redirect_uri": REDIRECT,
                "client_id": client_id,
                "client_secret": "wrong-secret",
            },
        )
        self.assertEqual(response.status_code, 401)
        self.assertEqual(response.json()["error"], "invalid_client")

    def test_configured_host_is_allowed_and_other_hosts_are_not(self) -> None:
        # Python already passes this allowlist to the MCP transport. The Go
        # server had no equivalent and rejected the public Host on loopback.
        endpoint = resolve_endpoint(
            parse_config(
                {
                    "connect": "cloudflare",
                    "listenPort": 7676,
                    "publicBaseUrl": "https://space.example.com",
                    "workspace": self.work.name,
                }
            )
        )
        security = TransportSecurityMiddleware(
            TransportSecuritySettings(
                allowed_hosts=list(endpoint.allowed_hosts),
                allowed_origins=list(endpoint.allowed_origins),
            )
        )

        async def check(host: str):
            scope = {
                "type": "http",
                "http_version": "1.1",
                "method": "POST",
                "scheme": "https",
                "path": "/mcp",
                "raw_path": b"/mcp",
                "query_string": b"",
                "headers": [
                    (b"host", host.encode()),
                    (b"content-type", b"application/json"),
                ],
                "client": ("127.0.0.1", 1234),
                "server": ("127.0.0.1", 7676),
            }

            async def receive():
                return {"type": "http.request", "body": b"{}", "more_body": False}

            return await security.validate_request(Request(scope, receive), is_post=True)

        allowed = asyncio.run(check("space.example.com"))
        self.assertIsNone(allowed)
        also = asyncio.run(check("space.example.com:443"))
        self.assertIsNone(also)
        denied = asyncio.run(check("evil.example"))
        self.assertIsNotNone(denied)
        assert denied is not None
        self.assertEqual(denied.status_code, 421)
        suffix = asyncio.run(check("space.example.com.evil"))
        self.assertIsNotNone(suffix)
        assert suffix is not None
        self.assertEqual(suffix.status_code, 421)

    def _register(self, method: str) -> tuple[str, str]:
        response = self.client.post(
            "/register",
            json={
                "client_name": "Gemini",
                "token_endpoint_auth_method": method,
                "redirect_uris": [REDIRECT],
            },
        )
        self.assertEqual(response.status_code, 201, response.text)
        body = response.json()
        self.assertEqual(body["token_endpoint_auth_method"], method)
        secret = body.get("client_secret") or ""
        if method == "none":
            self.assertFalse(secret)
        else:
            self.assertTrue(secret)
        return body["client_id"], secret

    def _approve(self, client_id: str) -> str:
        challenge = base64.urlsafe_b64encode(hashlib.sha256(b"verifier-1").digest()).rstrip(b"=").decode()
        start = self.client.get(
            "/authorize",
            params={
                "client_id": client_id,
                "redirect_uri": REDIRECT,
                "response_type": "code",
                "code_challenge": challenge,
                "code_challenge_method": "S256",
                "state": "st",
                "scope": "gemini-hands",
                "resource": "https://space.example.com/mcp",
            },
        )
        self.assertEqual(start.status_code, 302, start.text)
        txn = parse_qs(urlparse(start.headers["location"]).query)["txn"][0]
        approved = self.client.post("/oauth/approve", data={"txn": txn, "owner_token": self.owner})
        self.assertEqual(approved.status_code, 303, approved.text)
        return parse_qs(urlparse(approved.headers["location"]).query)["code"][0]

    def _exchange(self, client_id: str, secret: str, *, basic: bool) -> dict[str, str]:
        code = self._approve(client_id)
        data = {
            "grant_type": "authorization_code",
            "code": code,
            "code_verifier": "verifier-1",
            "redirect_uri": REDIRECT,
        }
        headers = {}
        if basic:
            headers["Authorization"] = basic_authorization(client_id, secret)
        else:
            data["client_id"] = client_id
            if secret:
                data["client_secret"] = secret
        response = self.client.post("/token", data=data, headers=headers)
        self.assertEqual(response.status_code, 200, response.text)
        body = response.json()
        self.assertTrue(body["access_token"])
        self.assertTrue(body["refresh_token"])
        return body

    def _refresh(self, client_id: str, secret: str, refresh: str, *, basic: bool) -> None:
        data = {"grant_type": "refresh_token", "refresh_token": refresh}
        headers = {}
        if basic:
            headers["Authorization"] = basic_authorization(client_id, secret)
        else:
            data["client_id"] = client_id
            if secret:
                data["client_secret"] = secret
        response = self.client.post("/token", data=data, headers=headers)
        self.assertEqual(response.status_code, 200, response.text)
        body = response.json()
        self.assertTrue(body["access_token"])
        self.assertTrue(body["refresh_token"])


if __name__ == "__main__":
    unittest.main()
