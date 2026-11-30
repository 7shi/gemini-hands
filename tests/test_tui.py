from __future__ import annotations

import os
import tempfile
import unittest
from pathlib import Path
from unittest.mock import MagicMock, patch

from gemini_hands.cli import main
from gemini_hands.config import Config, load_config, write_config
from gemini_hands.setup_flow import (
    SetupResult,
    config_from_form,
    first_https_url,
    mode_guide,
    preview_text,
)
from gemini_hands.tui import SetupApp
from gemini_hands.tunnel import TunnelHandle, bind_for_serve, needs_auto_tunnel, needs_funnel


class SetupFlowTests(unittest.TestCase):
    def setUp(self) -> None:
        from gemini_hands.i18n import set_language

        set_language("zh")

    def test_local_form_drops_a_public_url(self) -> None:
        config = config_from_form("local", "7676", "https://ignored.example")
        self.assertEqual(config.connect, "local")
        self.assertIsNone(config.public_base_url)
        self.assertEqual(config.listen_port, 7676)
        self.assertTrue(Path(config.workspace).is_absolute())

    def test_form_keeps_a_manual_workspace(self) -> None:
        with tempfile.TemporaryDirectory() as folder:
            config = config_from_form("local", "7676", "", workspace=folder, listen_host="10.0.0.5")
            self.assertEqual(config.workspace, str(Path(folder).resolve()))
            self.assertEqual(config.listen_host, "10.0.0.5")

    def test_remote_form_requires_https(self) -> None:
        from gemini_hands.config import ConfigError

        with self.assertRaises(ConfigError):
            config_from_form("tailscale", "7676", "http://machine.ts.net")

    def test_https_url_is_taken_from_command_output(self) -> None:
        text = "Funnel on:\nhttps://machine.tailnet.ts.net\n"
        self.assertEqual(first_https_url(text), "https://machine.tailnet.ts.net")
        self.assertIsNone(first_https_url("no url here"))
        mixed = "see https://github.com/cloudflare\nhttps://demo.trycloudflare.com\n"
        self.assertEqual(first_https_url(mixed, prefer="trycloudflare.com"), "https://demo.trycloudflare.com")
        terms = "terms (https://www.cloudflare.com/website-terms/) https://developers.cloudflare.com/cloudflare-one"
        self.assertIsNone(first_https_url(terms, prefer="trycloudflare.com"))

    def test_tailscale_preview_waits_for_startup(self) -> None:
        text = preview_text("tailscale", "7676", "")
        self.assertIn("本机监听 127.0.0.1:7676", text)
        self.assertIn("启动后自动开通 Funnel", text)
        self.assertIn("https://机器名.ts.net/mcp", text)
        self.assertIn("不用自己开 Funnel", mode_guide("tailscale", 7676))
        filled = preview_text("tailscale", "7676", "https://macbook-air.tailnet.ts.net")
        self.assertIn("网页版 Gemini 填这个: https://macbook-air.tailnet.ts.net/mcp", filled)
        self.assertTrue(needs_funnel(config_from_form("tailscale", "7676", "")))

    def test_cloudflare_preview_is_the_mcp_url_gemini_web_should_use(self) -> None:
        text = preview_text("cloudflare", "7676", "https://demo.trycloudflare.com")
        self.assertIn("本机监听 127.0.0.1:7676", text)
        self.assertIn("本机客户端: http://127.0.0.1:7676/mcp", text)
        self.assertIn("网页版 Gemini 填这个: https://demo.trycloudflare.com/mcp", text)
        self.assertIn("每次启动都会变", text)
        self.assertIn("不用自己申请", mode_guide("cloudflare", 7676))
        pending = preview_text("cloudflare", "7676", "")
        self.assertIn("启动后自动申请", pending)
        english = preview_text("cloudflare", "7676", "", language="en")
        self.assertIn("Local client:", english)
        self.assertIn("trycloudflare", english)

    def test_cloudflare_form_allows_an_empty_host(self) -> None:
        config = config_from_form("cloudflare", "7676", "")
        self.assertEqual(config.connect, "cloudflare")
        self.assertIsNone(config.public_base_url)
        self.assertTrue(needs_auto_tunnel(config))

    def test_marketing_cloudflare_url_is_not_a_named_tunnel(self) -> None:
        from gemini_hands.tunnel import needs_auto_tunnel as auto

        leftover = Config(connect="cloudflare", listen_port=7676, public_base_url="https://www.cloudflare.com")
        self.assertTrue(auto(leftover))

    def test_named_cloudflare_host_is_left_alone(self) -> None:
        with tempfile.TemporaryDirectory() as home:
            os.environ["GEMINI_HANDS_HOME"] = home
            self.addCleanup(os.environ.pop, "GEMINI_HANDS_HOME", None)
            config = config_from_form("cloudflare", "7676", "https://space.example.com")
            self.assertFalse(needs_auto_tunnel(config))
            bound = bind_for_serve(config, opener=lambda port: None)
            self.addCleanup(bound.sock.close)
            self.assertIsNone(bound.tunnel)
            self.assertEqual(bound.config.public_base_url, "https://space.example.com")

    def test_serve_opens_a_quick_tunnel_for_cloudflare(self) -> None:
        with tempfile.TemporaryDirectory() as home:
            os.environ["GEMINI_HANDS_HOME"] = home
            self.addCleanup(os.environ.pop, "GEMINI_HANDS_HOME", None)
            write_config(Config(connect="cloudflare", listen_port=7676))
            handle = TunnelHandle("https://auto.trycloudflare.com", process=MagicMock())

            def opener(port: int) -> TunnelHandle:
                return handle

            with (
                patch("gemini_hands.cli.serve") as serve,
                patch("gemini_hands.cli.require_tunnel_tools"),
                patch("gemini_hands.cli.bind_for_serve", wraps=lambda config: bind_for_serve(config, opener=opener)),
            ):
                main(["serve"])
            serve.assert_called_once()
            self.assertEqual(serve.call_args.args[0].public_base_url, "https://auto.trycloudflare.com")
            self.assertEqual(load_config().public_base_url, "https://auto.trycloudflare.com")
            serve.call_args.args[1].close()

    def test_serve_opens_funnel_for_tailscale(self) -> None:
        with tempfile.TemporaryDirectory() as home:
            os.environ["GEMINI_HANDS_HOME"] = home
            self.addCleanup(os.environ.pop, "GEMINI_HANDS_HOME", None)
            write_config(Config(connect="tailscale", listen_port=7676))

            with (
                patch("gemini_hands.cli.serve") as serve,
                patch("gemini_hands.cli.require_tunnel_tools"),
                patch(
                    "gemini_hands.cli.bind_for_serve",
                    wraps=lambda config: bind_for_serve(
                        config, funnel=lambda port: "https://macbook-air.tailnet.ts.net"
                    ),
                ),
            ):
                main(["serve"])
            serve.assert_called_once()
            self.assertEqual(serve.call_args.args[0].public_base_url, "https://macbook-air.tailnet.ts.net")
            self.assertEqual(load_config().public_base_url, "https://macbook-air.tailnet.ts.net")
            serve.call_args.args[1].close()

    def test_serve_exits_when_cloudflared_is_missing(self) -> None:
        from gemini_hands.config import ConfigError

        with tempfile.TemporaryDirectory() as home:
            os.environ["GEMINI_HANDS_HOME"] = home
            self.addCleanup(os.environ.pop, "GEMINI_HANDS_HOME", None)
            write_config(Config(connect="cloudflare", listen_port=7676, workspace=home))
            with (
                patch("gemini_hands.cli.require_tunnel_tools", side_effect=ConfigError("未找到 cloudflared。")),
                patch("gemini_hands.cli.serve") as serve,
                self.assertRaises(SystemExit) as raised,
            ):
                main(["serve"])
            self.assertEqual(raised.exception.code, 1)
            serve.assert_not_called()

    def test_serve_exits_when_tailscale_is_missing(self) -> None:
        from gemini_hands.config import ConfigError

        with tempfile.TemporaryDirectory() as home:
            os.environ["GEMINI_HANDS_HOME"] = home
            self.addCleanup(os.environ.pop, "GEMINI_HANDS_HOME", None)
            write_config(Config(connect="tailscale", listen_port=7676, workspace=home))
            with (
                patch("gemini_hands.cli.require_tunnel_tools", side_effect=ConfigError("未找到 tailscale。")),
                patch("gemini_hands.cli.serve") as serve,
                self.assertRaises(SystemExit) as raised,
            ):
                main(["serve"])
            self.assertEqual(raised.exception.code, 1)
            serve.assert_not_called()

    def test_serve_uses_an_existing_config(self) -> None:
        with tempfile.TemporaryDirectory() as home:
            os.environ["GEMINI_HANDS_HOME"] = home
            self.addCleanup(os.environ.pop, "GEMINI_HANDS_HOME", None)
            write_config(Config(connect="local", listen_port=7676))
            with patch("gemini_hands.cli.serve") as serve, patch("gemini_hands.cli.SetupApp") as setup:
                main(["serve"])
            serve.assert_called_once()
            setup.assert_not_called()
            serve.call_args.args[1].close()

    def test_serve_opens_setup_when_the_config_is_missing(self) -> None:
        with tempfile.TemporaryDirectory() as home:
            os.environ["GEMINI_HANDS_HOME"] = home
            self.addCleanup(os.environ.pop, "GEMINI_HANDS_HOME", None)
            result = SetupResult(
                Config(connect="local", listen_port=7676),
                True,
                True,
                "owner-token",
                Path(home) / "config.json",
            )

            class FakeApp:
                def __init__(self, existing: Config | None, **_kwargs) -> None:
                    self.existing = existing

                def run(self) -> SetupResult:
                    return result

            with (
                patch("sys.stdin.isatty", return_value=True),
                patch("gemini_hands.cli.SetupApp", FakeApp),
                patch("gemini_hands.cli.serve") as serve,
            ):
                main(["serve"])
            serve.assert_called_once()
            self.assertEqual(serve.call_args.args[0].connect, "local")
            serve.call_args.args[1].close()

    def test_serve_without_a_terminal_does_not_invent_a_config(self) -> None:
        with tempfile.TemporaryDirectory() as home:
            os.environ["GEMINI_HANDS_HOME"] = home
            self.addCleanup(os.environ.pop, "GEMINI_HANDS_HOME", None)
            with patch("sys.stdin.isatty", return_value=False), self.assertRaises(SystemExit) as raised:
                main(["serve"])
            self.assertEqual(raised.exception.code, 1)

    def test_plain_invocation_without_a_terminal_does_not_open_the_ui(self) -> None:
        with patch("sys.stdin.isatty", return_value=False), self.assertRaises(SystemExit) as raised:
            main([])
        self.assertEqual(raised.exception.code, 2)

    def test_config_show_and_set_update_an_existing_file(self) -> None:
        with tempfile.TemporaryDirectory() as home:
            os.environ["GEMINI_HANDS_HOME"] = home
            self.addCleanup(os.environ.pop, "GEMINI_HANDS_HOME", None)
            write_config(Config(connect="local", listen_port=7676, workspace=home))
            with patch("sys.stdout") as stdout:
                main(["config"])
            printed = "".join(call.args[0] for call in stdout.write.call_args_list if call.args)
            self.assertIn("7676", printed)
            main(["config", "set", f"workspace={home}", "port=7678"])
            loaded = load_config()
            self.assertEqual(loaded.listen_port, 7678)
            self.assertEqual(loaded.workspace, str(Path(home).resolve()))
            main(["config", "set", "--connect", "cloudflare"])
            self.assertEqual(load_config().connect, "cloudflare")
            self.assertIsNone(load_config().public_base_url)
            main(["config", "set", "language=zh"])
            self.assertEqual(load_config().language, "zh")

    def test_password_and_url_print_current_values(self) -> None:
        with tempfile.TemporaryDirectory() as home:
            os.environ["GEMINI_HANDS_HOME"] = home
            self.addCleanup(os.environ.pop, "GEMINI_HANDS_HOME", None)
            write_config(
                Config(
                    connect="tailscale",
                    listen_port=7676,
                    public_base_url="https://macbook-air.tailnet.ts.net",
                    workspace=home,
                )
            )
            from io import StringIO

            buf = StringIO()
            err = StringIO()
            with (
                patch("sys.stdout", buf),
                patch("sys.stderr", err),
                patch("gemini_hands.cli.copy_to_clipboard", return_value=True),
            ):
                main(["password"])
            token_line = buf.getvalue().strip().splitlines()[-1]
            self.assertGreaterEqual(len(token_line), 16)
            self.assertNotIn(" ", token_line)
            self.assertIn("Copied", err.getvalue())
            buf = StringIO()
            with patch("sys.stdout", buf):
                main(["url"])
            self.assertEqual(buf.getvalue().strip(), "https://macbook-air.tailnet.ts.net/mcp")

    def test_stop_without_a_server_says_so(self) -> None:
        with tempfile.TemporaryDirectory() as home:
            os.environ["GEMINI_HANDS_HOME"] = home
            self.addCleanup(os.environ.pop, "GEMINI_HANDS_HOME", None)
            write_config(Config(connect="local", listen_port=7676, workspace=home))
            from io import StringIO

            buf = StringIO()
            with patch("sys.stdout", buf):
                main(["stop"])
            self.assertIn("No Gemini Hands HTTP server is running", buf.getvalue())


class SetupScreenTests(unittest.IsolatedAsyncioTestCase):
    async def asyncSetUp(self) -> None:
        from gemini_hands.i18n import set_language

        set_language("en")

    async def test_save_and_start_writes_local_config(self) -> None:
        with tempfile.TemporaryDirectory() as home:
            os.environ["GEMINI_HANDS_HOME"] = home
            self.addCleanup(os.environ.pop, "GEMINI_HANDS_HOME", None)
            app = SetupApp(None)
            async with app.run_test(size=(100, 48)) as pilot:
                await pilot.click("#save-start")
            result = app.return_value
            assert result is not None
            self.assertTrue(result.start)
            self.assertEqual(result.config.connect, "local")
            loaded = load_config()
            self.assertEqual(loaded.listen_port, 7676)
            self.assertEqual(loaded.language, "en")
            self.assertTrue(result.created)
            self.assertGreaterEqual(len(result.token), 16)

    async def test_tailscale_save_without_a_host_waits_for_startup(self) -> None:
        with tempfile.TemporaryDirectory() as home:
            os.environ["GEMINI_HANDS_HOME"] = home
            self.addCleanup(os.environ.pop, "GEMINI_HANDS_HOME", None)
            app = SetupApp(None)
            async with app.run_test(size=(100, 48)) as pilot:
                await pilot.click("#tailscale")
                await pilot.pause()
                preview = str(pilot.app.screen.query_one("#preview").render())
                self.assertIn("Funnel is enabled on start", preview)
                await pilot.click("#save")
                await pilot.pause()
            loaded = load_config()
            self.assertEqual(loaded.connect, "tailscale")
            self.assertIsNone(loaded.public_base_url)

    async def test_form_can_switch_to_english(self) -> None:
        with tempfile.TemporaryDirectory() as home:
            os.environ["GEMINI_HANDS_HOME"] = home
            self.addCleanup(os.environ.pop, "GEMINI_HANDS_HOME", None)
            from gemini_hands.i18n import set_language

            set_language("zh")
            app = SetupApp(None)
            async with app.run_test(size=(100, 48)) as pilot:
                await pilot.click("#en")
                await pilot.pause()
                title = str(pilot.app.screen.query_one("#title").render())
                start = str(pilot.app.screen.query_one("#save-start").render())
            self.assertIn("Configure", title)
            self.assertIn("Save and start", start)

    async def test_home_shows_the_owner_password(self) -> None:
        with tempfile.TemporaryDirectory() as home:
            os.environ["GEMINI_HANDS_HOME"] = home
            self.addCleanup(os.environ.pop, "GEMINI_HANDS_HOME", None)
            write_config(Config(connect="local", listen_port=7676, workspace=home))
            app = SetupApp(load_config())
            async with app.run_test(size=(100, 24)) as pilot:
                shown = str(pilot.app.screen.query_one("#password").render())
            self.assertTrue(shown.startswith("Owner password:"))
            self.assertGreaterEqual(len(shown.split(":", 1)[1].strip()), 16)

    async def test_existing_home_opens_the_form_to_edit(self) -> None:
        with tempfile.TemporaryDirectory() as home:
            os.environ["GEMINI_HANDS_HOME"] = home
            self.addCleanup(os.environ.pop, "GEMINI_HANDS_HOME", None)
            write_config(Config(connect="local", listen_port=7676, workspace=home))
            app = SetupApp(load_config())
            async with app.run_test(size=(100, 48)) as pilot:
                self.assertIsNotNone(pilot.app.query("#reconfigure"))
                await pilot.click("#reconfigure")
                await pilot.pause()
                title = str(pilot.app.screen.query_one("#title").render())
                self.assertIn("Configure", title)

    async def test_setup_skips_home_and_opens_the_form(self) -> None:
        with tempfile.TemporaryDirectory() as home:
            os.environ["GEMINI_HANDS_HOME"] = home
            self.addCleanup(os.environ.pop, "GEMINI_HANDS_HOME", None)
            write_config(Config(connect="local", listen_port=7676, workspace=home))
            app = SetupApp(load_config(), edit=True)
            async with app.run_test(size=(100, 48)) as pilot:
                self.assertTrue(pilot.app.screen.query("#save"))
                self.assertTrue(pilot.app.screen.query("#back"))

    async def test_cloudflare_save_without_a_host_waits_for_startup(self) -> None:
        with tempfile.TemporaryDirectory() as home:
            os.environ["GEMINI_HANDS_HOME"] = home
            self.addCleanup(os.environ.pop, "GEMINI_HANDS_HOME", None)
            app = SetupApp(None)
            async with app.run_test(size=(100, 48)) as pilot:
                await pilot.click("#cloudflare")
                await pilot.pause()
                preview = str(pilot.app.screen.query_one("#preview").render())
                self.assertIn("trycloudflare URL is requested on start", preview)
                await pilot.click("#save")
                await pilot.pause()
            loaded = load_config()
            self.assertEqual(loaded.connect, "cloudflare")
            self.assertIsNone(loaded.public_base_url)


if __name__ == "__main__":
    unittest.main()
