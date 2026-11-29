from __future__ import annotations

import json
import os
import tempfile
import unittest
from pathlib import Path
from unittest.mock import patch

from gemini_hands.cli import main
from gemini_hands.config import Config, write_config
from gemini_hands.instance import LiveServer, find_running_server, format_live


class InstanceTests(unittest.TestCase):
    def setUp(self) -> None:
        from gemini_hands.i18n import set_language

        set_language("zh")

    def test_second_serve_prints_the_live_process_and_does_not_bind_again(self) -> None:
        with tempfile.TemporaryDirectory() as home:
            os.environ["GEMINI_HANDS_HOME"] = home
            self.addCleanup(os.environ.pop, "GEMINI_HANDS_HOME", None)
            write_config(Config(connect="local", listen_port=7676))
            live = LiveServer(
                pid=4242,
                listen_host="127.0.0.1",
                listen_port=7676,
                mcp_urls=("http://127.0.0.1:7676/mcp",),
            )
            Path(home, "http.json").write_text(
                json.dumps(
                    {
                        "pid": live.pid,
                        "listenHost": live.listen_host,
                        "listenPort": live.listen_port,
                        "mcpUrls": list(live.mcp_urls),
                    }
                ),
                encoding="utf-8",
            )
            with (
                patch("gemini_hands.instance.process_is_alive", return_value=True),
                patch("gemini_hands.instance.listener_pid", return_value=4242),
                patch("gemini_hands.cli.serve") as serve,
                patch("gemini_hands.cli.bind_for_serve") as bind,
            ):
                main(["serve"])
            serve.assert_not_called()
            bind.assert_not_called()

    def test_stale_pid_file_is_ignored(self) -> None:
        with tempfile.TemporaryDirectory() as home:
            os.environ["GEMINI_HANDS_HOME"] = home
            self.addCleanup(os.environ.pop, "GEMINI_HANDS_HOME", None)
            write_config(Config(connect="local", listen_port=7676))
            Path(home, "http.json").write_text(
                json.dumps(
                    {
                        "pid": 4242,
                        "listenHost": "127.0.0.1",
                        "listenPort": 7676,
                        "mcpUrls": ["http://127.0.0.1:7676/mcp"],
                    }
                ),
                encoding="utf-8",
            )
            with (
                patch("gemini_hands.instance.process_is_alive", return_value=False),
                patch("gemini_hands.instance.listener_pid", return_value=None),
                patch("gemini_hands.cli.serve") as serve,
                patch("gemini_hands.cli.bind_for_serve") as bind,
            ):
                bind.return_value.config = Config(connect="local", listen_port=7676)
                bind.return_value.sock = object()
                bind.return_value.tunnel = None
                main(["serve"])
            serve.assert_called_once()
            data = json.loads(Path(home, "http.json").read_text(encoding="utf-8"))
            self.assertEqual(data["pid"], os.getpid())

    def test_record_and_find_round_trip(self) -> None:
        with tempfile.TemporaryDirectory() as home:
            os.environ["GEMINI_HANDS_HOME"] = home
            self.addCleanup(os.environ.pop, "GEMINI_HANDS_HOME", None)
            config = Config(connect="local", listen_port=7676)
            Path(home, "http.json").write_text(
                json.dumps(
                    {
                        "pid": 4242,
                        "listenHost": "127.0.0.1",
                        "listenPort": 7676,
                        "mcpUrls": ["http://127.0.0.1:7676/mcp"],
                    }
                ),
                encoding="utf-8",
            )
            with (
                patch("gemini_hands.instance.process_is_alive", return_value=True),
                patch("gemini_hands.instance.listener_pid", return_value=4242),
            ):
                live = find_running_server(config)
            assert live is not None
            self.assertEqual(live.pid, 4242)
            self.assertEqual(live.listen_port, 7676)
            self.assertIn("已经在运行", format_live(live))
            self.assertIn("不会再启一份", format_live(live))
