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
                bad = client.post("/web/login", data={"owner_token": "wrong"})
                self.assertEqual(bad.status_code, 401)
            throttled = client.post("/web/login", data={"owner_token": token})
            self.assertEqual(throttled.status_code, 429)


if __name__ == "__main__":
    unittest.main()
