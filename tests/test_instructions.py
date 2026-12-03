from __future__ import annotations

import asyncio
import json
import os
import tempfile
import unittest
from pathlib import Path

from mcp.server.mcpserver import MCPServer

from gemini_hands.config import parse_config, resolve_endpoint
from gemini_hands.server import build_server, build_stdio_server
from gemini_hands.runtime import Runtime
from gemini_hands.tools import INSTRUCTIONS, guide_text, instructions


class InstructionTests(unittest.TestCase):
    def test_helper_keeps_the_static_guide_and_appends_the_root(self) -> None:
        with tempfile.TemporaryDirectory() as workspace:
            root = Path(workspace).resolve()
            text = instructions(root)
            mode = Runtime(1, root).sandbox_mode()
            self.assertTrue(text.startswith(guide_text(mode)))
            self.assertIn("configured workspace directory", INSTRUCTIONS)
            self.assertTrue(text.endswith(f"Workspace root: {root}\n"))
            self.assertEqual(text.count("Workspace root:"), 1)
            self.assertNotIn("project convention", text)
            self.assertNotIn("Skills:", text)
            self.assertNotIn("list_skills", text)

    def test_http_initialize_instructions_include_the_workspace_for_every_mode(self) -> None:
        with tempfile.TemporaryDirectory() as home, tempfile.TemporaryDirectory() as workspace:
            os.environ["GEMINI_HANDS_HOME"] = home
            self.addCleanup(os.environ.pop, "GEMINI_HANDS_HOME", None)
            root = Path(workspace).resolve()
            modes = (
                {"connect": "local", "listenPort": 7676, "workspace": str(root)},
                {
                    "connect": "tailscale",
                    "listenPort": 7676,
                    "publicBaseUrl": "https://machine.example.ts.net",
                    "workspace": str(root),
                },
                {
                    "connect": "cloudflare",
                    "listenPort": 7676,
                    "publicBaseUrl": "https://demo.trycloudflare.com",
                    "workspace": str(root),
                },
                {
                    "connect": "public",
                    "listenPort": 7676,
                    "publicBaseUrl": "https://space.example.com",
                    "workspace": str(root),
                },
            )
            for raw in modes:
                config = parse_config(raw)
                server, runtime = build_server(config, resolve_endpoint(config))
                with self.subTest(connect=config.connect):
                    self.assertEqual(runtime.workspace_root(), root)
                    self.assertIn(f"Workspace root: {root}", server.instructions or "")
                    self.assertTrue((server.instructions or "").startswith(guide_text(runtime.sandbox_mode())))
                    reported = json.loads(_tool_text(server, "server_info"))
                    self.assertEqual(reported["workspace"], str(root))
                    self.assertEqual(reported["connect"], config.connect)

    def test_stdio_instructions_include_the_workspace_and_server_info_does_not(self) -> None:
        with tempfile.TemporaryDirectory() as workspace:
            root = Path(workspace).resolve()
            server, runtime = build_stdio_server(2000, str(root))
            self.assertEqual(runtime.workspace_root(), root)
            self.assertIn(f"Workspace root: {root}", server.instructions or "")
            self.assertTrue((server.instructions or "").startswith(guide_text(runtime.sandbox_mode())))
            reported = json.loads(_tool_text(server, "server_info"))
            self.assertEqual(reported["transport"], "stdio")
            self.assertIs(reported["local"], True)
            self.assertEqual(reported["sandbox"], runtime.sandbox_mode())
            self.assertNotIn("workspace", reported)

    def test_stdio_without_a_workspace_uses_the_home_root(self) -> None:
        server, runtime = build_stdio_server(45_000)
        root = runtime.workspace_root()
        self.assertEqual(root, Path.home().resolve())
        self.assertIn(f"Workspace root: {root}", server.instructions or "")


def _tool_text(server: MCPServer, name: str) -> str:
    result = asyncio.run(server.call_tool(name, {}))
    return "".join(block.text for block in result.content if getattr(block, "type", "") == "text")


if __name__ == "__main__":
    unittest.main()
