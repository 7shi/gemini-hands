from __future__ import annotations

import os
import socket
import tempfile
import threading
import unittest
import urllib.request

import uvicorn

from gemini_hands.branding import ICON_PNG, ICON_SVG, TITLE, server_icons
from gemini_hands.config import parse_config
from gemini_hands.server import http_app


class BrandingTests(unittest.TestCase):
    def test_png_is_a_512_icon(self) -> None:
        self.assertTrue(ICON_PNG.startswith(b"\x89PNG\r\n\x1a\n"))
        self.assertGreater(len(ICON_PNG), 400)
        self.assertIn("F6C945", ICON_SVG)
        icons = server_icons("https://demo.trycloudflare.com")
        self.assertEqual(icons[0].src, "https://demo.trycloudflare.com/icon.png")
        self.assertTrue(server_icons(None)[0].src.startswith("data:image/png"))

    def test_http_serves_the_icon_without_auth(self) -> None:
        with tempfile.TemporaryDirectory() as home:
            os.environ["GEMINI_HANDS_HOME"] = home
            self.addCleanup(os.environ.pop, "GEMINI_HANDS_HOME", None)
            port = _free_port()
            config = parse_config({"connect": "local", "listenPort": port, "holdMs": 2000})
            app, _endpoint, _runtime = http_app(config)
            server = uvicorn.Server(uvicorn.Config(app, host="127.0.0.1", port=port, log_level="error"))
            server.install_signal_handlers = lambda: None  # type: ignore[method-assign]
            threading.Thread(target=server.run, daemon=True).start()
            self.addCleanup(lambda: setattr(server, "should_exit", True))
            _wait_for_port(port)
            png = urllib.request.urlopen(f"http://127.0.0.1:{port}/icon.png", timeout=5).read()
            self.assertTrue(png.startswith(b"\x89PNG"))
            svg = urllib.request.urlopen(f"http://127.0.0.1:{port}/icon.svg", timeout=5).read().decode()
            self.assertIn(TITLE.split()[0], svg)


def _free_port() -> int:
    with socket.socket() as sock:
        sock.bind(("127.0.0.1", 0))
        return int(sock.getsockname()[1])


def _wait_for_port(port: int) -> None:
    import time

    for _ in range(50):
        try:
            with socket.create_connection(("127.0.0.1", port), 0.2):
                return
        except OSError:
            time.sleep(0.1)
    raise RuntimeError(f"server did not listen on {port}")
