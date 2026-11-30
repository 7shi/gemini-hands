from __future__ import annotations

import time
import unittest
from urllib.parse import parse_qs, urlparse

from mcp.server.auth.provider import AuthorizationParams, AuthorizeError, RegistrationError
from mcp.shared.auth import OAuthClientInformationFull
from pydantic import AnyUrl

from gemini_hands.oauth_provider import OwnerOAuthProvider, redirect_allowed


class OAuthTests(unittest.IsolatedAsyncioTestCase):
    async def test_wrong_password_does_not_issue_a_code(self) -> None:
        provider, client = _provider()
        txn = await _txn(provider, client)
        with self.assertRaises(AuthorizeError):
            provider.approve(txn, "nope")

    async def test_refresh_stays_valid_during_grace_and_then_expires(self) -> None:
        provider, client = _provider()
        txn = await _txn(provider, client)
        target = provider.approve(txn, "owner-password-ok")
        code = parse_qs(urlparse(target).query)["code"][0]
        loaded = await provider.load_authorization_code(client, code)
        assert loaded is not None
        issued = await provider.exchange_authorization_code(client, loaded)
        assert issued.refresh_token is not None
        current = await provider.load_refresh_token(client, issued.refresh_token)
        assert current is not None
        rotated = await provider.exchange_refresh_token(client, current, ["gemini-hands"])
        self.assertNotEqual(rotated.refresh_token, issued.refresh_token)
        still = await provider.load_refresh_token(client, issued.refresh_token)
        self.assertIsNotNone(still)
        provider.grace[issued.refresh_token].until = time.time() - 1
        self.assertIsNone(await provider.load_refresh_token(client, issued.refresh_token))

    async def test_gemini_registers_all_six_google_redirects(self) -> None:
        provider, _client = _provider()
        uris = [
            "https://oauth-redirect.googleusercontent.com/r/user_bound_custom-mcp",
            "https://oauth-redirect-sandbox.googleusercontent.com/r/user_bound_custom-mcp",
            "https://oauth-redirect-test.googleusercontent.com/r/user_bound_custom-mcp",
            "https://oauth-redirect.googleusercontent.com/a/user_bound_custom-mcp",
            "https://oauth-redirect-sandbox.googleusercontent.com/a/user_bound_custom-mcp",
            "https://oauth-redirect-test.googleusercontent.com/a/user_bound_custom-mcp",
        ]
        for uri in uris:
            self.assertTrue(redirect_allowed(uri), uri)
        client = OAuthClientInformationFull(
            client_id="spark",
            redirect_uris=[AnyUrl(uri) for uri in uris],
        )
        await provider.register_client(client)
        self.assertIn("spark", provider.clients)

    async def test_unknown_register_redirect_is_a_registration_error(self) -> None:
        provider, _client = _provider()
        with self.assertRaises(RegistrationError):
            await provider.register_client(
                OAuthClientInformationFull(
                    client_id="evil",
                    redirect_uris=[AnyUrl("https://evil.example/callback")],
                )
            )

    async def test_public_redirect_hosts_are_rejected(self) -> None:
        provider, client = _provider()
        with self.assertRaises(AuthorizeError):
            await provider.authorize(client, AuthorizationParams(
                state=None,
                scopes=["gemini-hands"],
                code_challenge="challenge",
                redirect_uri=AnyUrl("https://evil.example/callback"),
                redirect_uri_provided_explicitly=True,
                resource="https://space.example/mcp",
            ))

    async def test_loopback_redirects_reject_non_http_schemes(self) -> None:
        self.assertTrue(redirect_allowed("http://localhost:8080/cb"))
        self.assertTrue(redirect_allowed("https://127.0.0.1/cb"))
        self.assertFalse(redirect_allowed("javascript://localhost/%0aalert(1)"))
        self.assertFalse(redirect_allowed("file://localhost/etc/passwd"))
        self.assertFalse(redirect_allowed("ftp://127.0.0.1/x"))

    async def test_approval_page_shows_client_and_expires_after_repeated_failures(self) -> None:
        provider, client = _provider()
        txn = await _txn(provider, client)
        page = provider.approval_page(txn)
        self.assertIn("gemini", page)
        self.assertIn("https://gemini.google.com/callback", page)
        for _ in range(5):
            with self.assertRaises(AuthorizeError):
                provider.approve(txn, "wrong")
        self.assertNotIn(txn, provider.pending)

    async def test_client_registration_flood_does_not_evict_active_client(self) -> None:
        from gemini_hands.oauth_provider import MAX_CLIENTS

        provider, client = _provider()
        txn = await _txn(provider, client)
        target = provider.approve(txn, "owner-password-ok")
        code = parse_qs(urlparse(target).query)["code"][0]
        loaded = await provider.load_authorization_code(client, code)
        assert loaded is not None
        await provider.exchange_authorization_code(client, loaded)

        for i in range(MAX_CLIENTS + 20):
            await provider.register_client(
                OAuthClientInformationFull(
                    client_id=f"spam-{i}",
                    redirect_uris=[AnyUrl("https://gemini.google.com/callback")],
                )
            )
        self.assertIn("gemini", provider.clients)
        self.assertLessEqual(len(provider.clients), MAX_CLIENTS)

    async def test_client_registration_rejects_when_all_slots_are_active(self) -> None:
        from gemini_hands.oauth_provider import MAX_CLIENTS

        provider, _ = _provider()
        for i in range(MAX_CLIENTS):
            c = OAuthClientInformationFull(
                client_id=f"active-{i}",
                redirect_uris=[AnyUrl("https://gemini.google.com/callback")],
            )
            await provider.register_client(c)
            provider._issue(f"active-{i}", ["gemini-hands"], "https://space.example/mcp")

        with self.assertRaises(RegistrationError):
            await provider.register_client(
                OAuthClientInformationFull(
                    client_id="overflow",
                    redirect_uris=[AnyUrl("https://gemini.google.com/callback")],
                )
            )
        self.assertNotIn("overflow", provider.clients)
        self.assertIn("active-0", provider.clients)

    async def test_state_persists_across_provider_restarts(self) -> None:
        import stat
        import tempfile
        from pathlib import Path

        with tempfile.TemporaryDirectory() as tmp:
            state_file = Path(tmp) / "oauth.json"
            first = OwnerOAuthProvider(
                "owner-password-ok",
                {"https://space.example/mcp"},
                "https://space.example",
                state_path=state_file,
            )
            client = OAuthClientInformationFull(
                client_id="gemini-persist",
                redirect_uris=[AnyUrl("https://gemini.google.com/callback")],
            )
            txn = await _txn(first, client)
            target = first.approve(txn, "owner-password-ok")
            code = parse_qs(urlparse(target).query)["code"][0]
            loaded = await first.load_authorization_code(client, code)
            assert loaded is not None
            issued = await first.exchange_authorization_code(client, loaded)
            self.assertEqual(stat.S_IMODE(state_file.stat().st_mode), 0o600)

            restarted = OwnerOAuthProvider(
                "owner-password-ok",
                {"https://space.example/mcp"},
                "https://space.example",
                state_path=state_file,
            )
            self.assertIsNotNone(await restarted.get_client("gemini-persist"))
            self.assertIsNotNone(await restarted.load_access_token(issued.access_token))
            assert issued.refresh_token is not None
            self.assertIsNotNone(await restarted.load_refresh_token(client, issued.refresh_token))

    async def test_pending_flood_rejects_new_requests_instead_of_evicting_owner_txn(self) -> None:
        from gemini_hands.oauth_provider import MAX_PENDING

        provider, client = _provider()
        owner_txn = await _txn(provider, client)
        for _ in range(MAX_PENDING - 1):
            await provider.authorize(
                client,
                AuthorizationParams(
                    state=None,
                    scopes=["gemini-hands"],
                    code_challenge="challenge",
                    redirect_uri=AnyUrl("https://gemini.google.com/callback"),
                    redirect_uri_provided_explicitly=True,
                    resource="https://space.example/mcp",
                ),
            )
        with self.assertRaises(AuthorizeError):
            await provider.authorize(
                client,
                AuthorizationParams(
                    state=None,
                    scopes=["gemini-hands"],
                    code_challenge="challenge",
                    redirect_uri=AnyUrl("https://gemini.google.com/callback"),
                    redirect_uri_provided_explicitly=True,
                    resource="https://space.example/mcp",
                ),
            )
        self.assertIn(owner_txn, provider.pending)
        target = provider.approve(owner_txn, "owner-password-ok")
        self.assertIn("code=", target)


def _provider() -> tuple[OwnerOAuthProvider, OAuthClientInformationFull]:
    provider = OwnerOAuthProvider(
        "owner-password-ok",
        {"https://space.example/mcp"},
        "https://space.example",
        grace_seconds=300,
    )
    client = OAuthClientInformationFull(
        client_id="gemini",
        redirect_uris=[AnyUrl("https://gemini.google.com/callback")],
    )
    return provider, client


async def _txn(provider: OwnerOAuthProvider, client: OAuthClientInformationFull) -> str:
    await provider.register_client(client)
    url = await provider.authorize(client, AuthorizationParams(
        state="xyz",
        scopes=["gemini-hands"],
        code_challenge="challenge",
        redirect_uri=AnyUrl("https://gemini.google.com/callback"),
        redirect_uri_provided_explicitly=True,
        resource="https://space.example/mcp",
    ))
    return urlparse(url).query.split("txn=")[1]


if __name__ == "__main__":
    unittest.main()
