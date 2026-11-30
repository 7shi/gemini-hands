from __future__ import annotations

import os
import tempfile
import unittest

from starlette.testclient import TestClient

from gemini_hands.config import parse_config
from gemini_hands.server import http_app


class WebSecurityTests(unittest.TestCase):
    def test_remote_healthz_hides_workspace_and_login_sets_secure_cookie_and_throttles(self) -> None:
        with tempfile.TemporaryDirectory() as home, tempfile.TemporaryDirectory() as work:
            os.environ["GEMINI_HANDS_HOME"] = home
            self.addCleanup(os.environ.pop, "GEMINI_HANDS_HOME", None)
            config = parse_config(
                {
                    "connect": "public",
                    "listenPort": 7676,
                    "publicBaseUrl": "https://space.example.com",
                    "workspace": work,
                }
            )
            app, _endpoint, _runtime = http_app(config)
            client = TestClient(app, base_url="https://space.example.com", follow_redirects=False)

            health = client.get("/healthz").json()
            self.assertTrue(health["ok"])
            self.assertNotIn("workspace", health)
            self.assertNotIn("listen", health)

            from gemini_hands.auth import load_owner_token

            token = load_owner_token({"GEMINI_HANDS_HOME": home})
            ok = client.post("/web/login", data={"owner_token": token})
            self.assertEqual(ok.status_code, 303)
            self.assertIn("Secure", ok.headers.get("set-cookie", ""))

            for _ in range(10):
                bad = client.post(
                    "/web/login",
                    data={"owner_token": "wrong"},
                    headers={"CF-Connecting-IP": "203.0.113.10"},
                )
                self.assertEqual(bad.status_code, 401)
            throttled = client.post(
                "/web/login",
                data={"owner_token": token},
                headers={"CF-Connecting-IP": "203.0.113.10"},
            )
            self.assertEqual(throttled.status_code, 429)

            other_ip = client.post(
                "/web/login",
                data={"owner_token": token},
                headers={"CF-Connecting-IP": "198.51.100.20"},
            )
            self.assertEqual(other_ip.status_code, 303)

    def test_remote_destructive_command_requires_web_approval_and_web_shows_args(self) -> None:
        import asyncio
        from mcp.server.mcpserver.exceptions import ToolError
        from gemini_hands.tools import dispatch

        with tempfile.TemporaryDirectory() as home, tempfile.TemporaryDirectory() as work:
            os.environ["GEMINI_HANDS_HOME"] = home
            self.addCleanup(os.environ.pop, "GEMINI_HANDS_HOME", None)
            config = parse_config(
                {
                    "connect": "public",
                    "listenPort": 7676,
                    "publicBaseUrl": "https://space.example.com",
                    "workspace": work,
                }
            )
            app, _endpoint, runtime = http_app(config)
            session = runtime.session("remote-s1")

            # Even with Confirm=True, a remote destructive command is refused until approved on /web
            with self.assertRaises(ToolError) as caught:
                asyncio.run(dispatch(runtime, session, "run_command", {
                    "CommandLine": "printf ok && echo hi\nrm -rf /",
                    "toolSummary": "Test guard",
                    "WaitMsBeforeAsync": 1000,
                    "Confirm": True,
                }))
            self.assertIn("audit page", str(caught.exception))
            pending = runtime.pending_approvals()
            self.assertEqual(len(pending), 1)
            approval_id = pending[0].approval_id

            # Record a normal activity entry and verify /web renders Args + Pending Approvals
            runtime.record("remote-s1", "read_file", {"Path": f"{work}/a.txt"}, "1: hi", False)

            from gemini_hands.auth import load_owner_token

            token = load_owner_token({"GEMINI_HANDS_HOME": home})
            client = TestClient(app, base_url="https://space.example.com", follow_redirects=False)
            login = client.post("/web/login", data={"owner_token": token})
            self.assertEqual(login.status_code, 303)
            cookie = login.headers["set-cookie"].split(";")[0]

            page = client.get("/web", headers={"Cookie": cookie})
            self.assertEqual(page.status_code, 200)
            self.assertIn(approval_id, page.text)
            self.assertIn(f"{work}/a.txt", page.text)

            # Owner approves on /web
            approved = client.post("/web/approve", data={"approval_id": approval_id}, headers={"Cookie": cookie})
            self.assertEqual(approved.status_code, 303)
            self.assertTrue(runtime.consume_approval("remote-s1", pending[0].command))
            # One-time approval cannot be reused
            self.assertFalse(runtime.consume_approval("remote-s1", pending[0].command))


if __name__ == "__main__":
    unittest.main()
