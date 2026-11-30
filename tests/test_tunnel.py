from __future__ import annotations

import io
import os
import tempfile
import unittest
from pathlib import Path
from unittest.mock import MagicMock

from gemini_hands.config import Config, ConfigError, load_config, write_config
from gemini_hands.tunnel import (
    TunnelHandle,
    bind_for_serve,
    claim_listen_port,
    enable_funnel,
    ensure_cloudflared,
    ensure_tailscale,
    funnel_url_from_status,
    funnel_url_from_text,
    require_tunnel_tools,
    start_quick_tunnel,
    trycloudflare_url,
)


class FakePopen:
    def __init__(self, args, **kwargs) -> None:
        self.args = args
        self.stdout = io.StringIO(
            "INF Thank you (https://www.cloudflare.com/website-terms/) "
            "https://developers.cloudflare.com/cloudflare-one/connections/connect-apps\n"
            "INF Requesting new quick Tunnel on trycloudflare.com...\n"
            "INF | https://auto.trycloudflare.com\n"
        )
        self._code: int | None = None

    def poll(self) -> int | None:
        return self._code

    def terminate(self) -> None:
        self._code = 0

    def wait(self, timeout: float | None = None) -> int:
        self._code = 0
        return 0

    def kill(self) -> None:
        self._code = 1


class TunnelTests(unittest.TestCase):
    def setUp(self) -> None:
        from gemini_hands.i18n import set_language

        set_language("zh")

    def test_terms_of_use_links_are_not_the_tunnel(self) -> None:
        terms = (
            "Thank you (https://www.cloudflare.com/website-terms/) "
            "https://developers.cloudflare.com/cloudflare-one/connections/connect-apps"
        )
        self.assertIsNone(trycloudflare_url(terms))
        self.assertEqual(
            trycloudflare_url("visit https://auto.trycloudflare.com now"),
            "https://auto.trycloudflare.com",
        )

    def test_claim_listen_port_skips_an_occupied_port(self) -> None:
        import socket

        with socket.socket(socket.AF_INET, socket.SOCK_STREAM) as sock:
            sock.setsockopt(socket.SOL_SOCKET, socket.SO_REUSEADDR, 1)
            sock.bind(("127.0.0.1", 0))
            sock.listen(1)
            occupied = sock.getsockname()[1]
            claimed, holder = claim_listen_port(occupied)
        self.assertNotEqual(claimed, occupied)
        self.assertIsNotNone(holder)

    def test_occupied_port_is_replaced_and_saved(self) -> None:
        import socket

        with tempfile.TemporaryDirectory() as home:
            os.environ["GEMINI_HANDS_HOME"] = home
            self.addCleanup(os.environ.pop, "GEMINI_HANDS_HOME", None)
            blocker = socket.socket(socket.AF_INET, socket.SOCK_STREAM)
            blocker.bind(("127.0.0.1", 0))
            blocker.listen(1)
            occupied = blocker.getsockname()[1]
            try:
                write_config(Config(connect="local", listen_port=occupied))
                bound = bind_for_serve(Config(connect="local", listen_port=occupied))
            finally:
                blocker.close()
            self.addCleanup(bound.sock.close)
            self.assertNotEqual(bound.config.listen_port, occupied)
            self.assertEqual(load_config().listen_port, bound.config.listen_port)

    def test_quick_tunnel_reads_the_trycloudflare_url(self) -> None:
        with tempfile.TemporaryDirectory() as home:
            os.environ["GEMINI_HANDS_HOME"] = home
            self.addCleanup(os.environ.pop, "GEMINI_HANDS_HOME", None)
            handle = start_quick_tunnel(7676, popen=FakePopen, binary="/opt/fake/cloudflared")
            self.assertEqual(handle.url, "https://auto.trycloudflare.com")
            log = Path(home, "cloudflared.log").read_text(encoding="utf-8")
            self.assertIn("trycloudflare.com", log)
            handle.close()

    def test_funnel_url_comes_from_ts_net_status(self) -> None:
        mixed = "see https://github.com/tailscale/tailscale\nhttps://macbook-air.tailnet.ts.net/\n"
        self.assertEqual(funnel_url_from_text(mixed), "https://macbook-air.tailnet.ts.net")
        self.assertIsNone(funnel_url_from_text("https://www.cloudflare.com"))
        self.assertEqual(
            funnel_url_from_status(
                {
                    "Web": {
                        "macbook-air.tailnet.ts.net:443": {
                            "Handlers": {"/": {"Proxy": "http://127.0.0.1:7676"}}
                        }
                    }
                }
            ),
            "https://macbook-air.tailnet.ts.net",
        )

    def test_enable_funnel_reads_the_background_url(self) -> None:
        with tempfile.TemporaryDirectory() as home:
            os.environ["GEMINI_HANDS_HOME"] = home
            self.addCleanup(os.environ.pop, "GEMINI_HANDS_HOME", None)

            def fake_run(argv, **kwargs):
                result = MagicMock()
                result.returncode = 0
                result.stderr = ""
                if argv[1:] == ["status"]:
                    result.stdout = "100.64.0.1   macbook-air"
                elif argv[1:4] == ["funnel", "--bg", "--yes"]:
                    result.stdout = (
                        "Available on the internet:\n\n"
                        "https://macbook-air.tailnet.ts.net/\n"
                        "|-- proxy http://127.0.0.1:7676\n"
                    )
                else:
                    result.stdout = ""
                return result

            url = enable_funnel(7676, run=fake_run, binary="/opt/fake/tailscale")
            self.assertEqual(url, "https://macbook-air.tailnet.ts.net")
            log = Path(home, "tailscale.log").read_text(encoding="utf-8")
            self.assertIn("funnel --bg --yes 7676", log)

    def test_missing_tunnel_binaries_are_a_config_error(self) -> None:
        def none(_name: str) -> None:
            return None

        with self.assertRaises(ConfigError) as raised:
            ensure_cloudflared(which=none)
        self.assertIn("cloudflared", str(raised.exception))
        self.assertIn("启动前必须装好", str(raised.exception))
        with self.assertRaises(ConfigError) as raised:
            ensure_tailscale(which=none)
        self.assertIn("tailscale", str(raised.exception))
        with self.assertRaises(ConfigError):
            require_tunnel_tools(Config(connect="cloudflare", listen_port=7676), which=none)
        with self.assertRaises(ConfigError):
            require_tunnel_tools(Config(connect="tailscale", listen_port=7676), which=none)
        require_tunnel_tools(Config(connect="local", listen_port=7676), which=none)

    def test_bind_for_serve_stops_without_opening_a_port_when_the_tool_is_missing(self) -> None:
        from unittest.mock import patch

        with tempfile.TemporaryDirectory() as home:
            os.environ["GEMINI_HANDS_HOME"] = home
            self.addCleanup(os.environ.pop, "GEMINI_HANDS_HOME", None)
            with patch("gemini_hands.tunnel.find_tailscale", return_value=None):
                with self.assertRaises(ConfigError) as raised:
                    bind_for_serve(Config(connect="tailscale", listen_port=7676))
            self.assertIn("tailscale", str(raised.exception))

    def test_bind_for_serve_writes_the_funnel_url(self) -> None:
        with tempfile.TemporaryDirectory() as home:
            os.environ["GEMINI_HANDS_HOME"] = home
            self.addCleanup(os.environ.pop, "GEMINI_HANDS_HOME", None)
            bound = bind_for_serve(
                Config(connect="tailscale", listen_port=7676),
                funnel=lambda port: "https://macbook-air.tailnet.ts.net",
            )
            self.addCleanup(bound.sock.close)
            self.assertIsNone(bound.tunnel)
            self.assertEqual(bound.config.public_base_url, "https://macbook-air.tailnet.ts.net")
            self.assertEqual(load_config().public_base_url, "https://macbook-air.tailnet.ts.net")

    def test_handle_terminates_a_running_process(self) -> None:
        proc = MagicMock()
        proc.poll.return_value = None
        TunnelHandle("https://x.trycloudflare.com", proc).close()
        proc.terminate.assert_called_once()

    def test_bind_for_serve_closes_socket_when_tunnel_fails(self) -> None:
        with tempfile.TemporaryDirectory() as home:
            os.environ["GEMINI_HANDS_HOME"] = home
            self.addCleanup(os.environ.pop, "GEMINI_HANDS_HOME", None)
            opened_sockets: list[object] = []

            from gemini_hands.tunnel import take_listen_socket as real_take

            def tracking_take(host: str, preferred: int):
                sock, port, holder = real_take(host, preferred)
                opened_sockets.append(sock)
                return sock, port, holder

            from unittest.mock import patch

            with patch("gemini_hands.tunnel.take_listen_socket", side_effect=tracking_take):
                with self.assertRaises(ConfigError):
                    bind_for_serve(
                        Config(connect="tailscale", listen_port=0),
                        funnel=lambda _port: (_ for _ in ()).throw(ConfigError("boom")),
                    )
            self.assertEqual(len(opened_sockets), 1)
            self.assertEqual(opened_sockets[0].fileno(), -1)
