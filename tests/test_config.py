from __future__ import annotations

import tempfile
import unittest
from pathlib import Path

from gemini_hands.config import ConfigError, config_dir, parse_config, resolve_endpoint, write_config, load_config


class ConfigTests(unittest.TestCase):
    def test_workspace_expands_home_and_rejects_a_relative_path(self) -> None:
        from gemini_hands.config import expand_workspace

        parsed = parse_config({"connect": "local", "workspace": "~"})
        self.assertTrue(Path(parsed.workspace).is_absolute())  # type: ignore[arg-type]
        with tempfile.TemporaryDirectory() as tmp:
            folder = Path(tmp) / "proj"
            folder.mkdir()
            config = parse_config({"connect": "local", "workspace": str(folder)})
            self.assertEqual(config.workspace, str(folder.resolve()))
        with self.assertRaises(ConfigError):
            expand_workspace("relative/path")

    def test_local_keeps_loopback_and_advertises_localhost(self) -> None:
        endpoint = resolve_endpoint(parse_config({"connect": "local", "listenPort": 7676}))
        self.assertEqual(endpoint.listen_host, "127.0.0.1")
        self.assertEqual(endpoint.mcp_urls, ("http://127.0.0.1:7676/mcp",))
        self.assertIn("localhost:*", endpoint.allowed_hosts)

    def test_tunnel_stays_on_loopback_and_adds_public_url(self) -> None:
        endpoint = resolve_endpoint(
            parse_config(
                {
                    "connect": "cloudflare",
                    "listenPort": 7676,
                    "publicBaseUrl": "https://demo.trycloudflare.com/mcp",
                }
            )
        )
        self.assertEqual(endpoint.listen_host, "127.0.0.1")
        self.assertEqual(endpoint.public_base_url, "https://demo.trycloudflare.com")
        self.assertEqual(
            endpoint.mcp_urls,
            (
                "http://127.0.0.1:7676/mcp",
                "https://demo.trycloudflare.com/mcp",
            ),
        )
        self.assertIn("demo.trycloudflare.com", endpoint.allowed_hosts)
        self.assertIn("https://gemini.google.com", endpoint.allowed_origins)

    def test_public_listens_on_all_interfaces(self) -> None:
        endpoint = resolve_endpoint(
            parse_config({"connect": "public", "publicBaseUrl": "https://space.example.com"})
        )
        self.assertEqual(endpoint.listen_host, "0.0.0.0")
        self.assertIn("https://space.example.com/mcp", endpoint.mcp_urls)

    def test_remote_mode_rejects_plain_http(self) -> None:
        with self.assertRaises(ConfigError):
            parse_config({"connect": "tailscale", "publicBaseUrl": "http://machine.ts.net"})

    def test_remote_mode_requires_a_url(self) -> None:
        with self.assertRaises(ConfigError):
            parse_config({"connect": "public"})

    def test_language_defaults_to_en_and_rejects_unknown_values(self) -> None:
        config = parse_config({"connect": "local"})
        self.assertEqual(config.language, "en")
        self.assertEqual(parse_config({"connect": "local", "language": "zh"}).language, "zh")
        with self.assertRaises(ConfigError):
            parse_config({"connect": "local", "language": "fr"})

    def test_apply_updates_changes_workspace_and_clears_url_when_mode_switches(self) -> None:
        from gemini_hands.config import apply_updates, parse_set_pairs

        config = parse_config(
            {
                "connect": "tailscale",
                "listenPort": 7676,
                "publicBaseUrl": "https://macbook-air.tailnet.ts.net",
                "workspace": "/tmp",
            }
        )
        updated = apply_updates(config, parse_set_pairs(["workspace=~", "port=7677"]))
        self.assertEqual(updated.listen_port, 7677)
        self.assertEqual(updated.public_base_url, "https://macbook-air.tailnet.ts.net")
        switched = apply_updates(config, parse_set_pairs(["connect=cloudflare"]))
        self.assertEqual(switched.connect, "cloudflare")
        self.assertIsNone(switched.public_base_url)
        self.assertEqual(config.language, "en")
        chinese = apply_updates(config, parse_set_pairs(["language=zh"]))
        self.assertEqual(chinese.language, "zh")
        self.assertEqual(chinese.public_base_url, "https://macbook-air.tailnet.ts.net")

    def test_tailscale_can_wait_for_a_funnel_url(self) -> None:
        config = parse_config({"connect": "tailscale", "listenPort": 7676})
        self.assertEqual(config.connect, "tailscale")
        self.assertIsNone(config.public_base_url)

    def test_old_home_directory_is_renamed(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            home = Path(tmp)
            old = home / ".gemini-space"
            old.mkdir()
            (old / "keep.txt").write_text("ok", encoding="utf-8")
            path = config_dir({"HOME": str(home)})
            self.assertEqual(path, home / ".gemini-hands")
            self.assertTrue((path / "keep.txt").is_file())
            self.assertFalse(old.exists())

    def test_round_trip_uses_the_config_home(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            env = {"GEMINI_HANDS_HOME": tmp, "HOME": tmp}
            write_config(parse_config({"connect": "local"}), env)
            loaded = load_config(env)
            self.assertEqual(loaded.connect, "local")
            self.assertTrue((Path(tmp) / "config.json").is_file())

    def test_parse_set_pairs_accepts_space_separated_single_pair(self) -> None:
        from gemini_hands.config import parse_set_pairs

        self.assertEqual(parse_set_pairs(["workspace", "/tmp"]), {"workspace": "/tmp"})
        self.assertEqual(parse_set_pairs(["port", "8080"]), {"listenPort": 8080})

    def test_env_lang_overrides_config_language(self) -> None:
        from gemini_hands.i18n import apply_config_language, current_language

        apply_config_language("zh", {"GEMINI_HANDS_LANG": "en"})
        self.assertEqual(current_language(), "en")
        apply_config_language("zh", {})
        self.assertEqual(current_language(), "zh")


if __name__ == "__main__":
    unittest.main()
