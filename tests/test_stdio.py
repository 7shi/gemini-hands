from __future__ import annotations

import os
import sys
import tempfile
import unittest
from pathlib import Path

from mcp import ClientSession
from mcp.client.stdio import StdioServerParameters, stdio_client

from gemini_hands.config import Config, write_config


class StdioTests(unittest.IsolatedAsyncioTestCase):
    async def test_subprocess_lists_tools_and_reports_stdio(self) -> None:
        params = StdioServerParameters(
            command=sys.executable,
            args=["-m", "gemini_hands", "stdio"],
        )
        async with stdio_client(params) as (read, write):
            async with ClientSession(read, write) as session:
                await session.initialize()
                listed = await session.list_tools()
                names = {tool.name for tool in listed.tools}
                self.assertIn("read_file", names)
                self.assertIn("run_command", names)
                info = await session.call_tool("server_info", {})
                text = "".join(block.text for block in info.content if block.type == "text")
                self.assertIn("stdio", text)
                self.assertFalse(info.is_error)

    async def test_subprocess_initialize_includes_configured_workspace(self) -> None:
        with tempfile.TemporaryDirectory() as home, tempfile.TemporaryDirectory() as workspace:
            root = Path(workspace).resolve()
            env = os.environ.copy()
            env["GEMINI_HANDS_HOME"] = home
            write_config(Config(connect="local", listen_port=7676, workspace=str(root)), env)
            params = StdioServerParameters(
                command=sys.executable,
                args=["-m", "gemini_hands", "stdio"],
                env=env,
            )
            async with stdio_client(params) as (read, write):
                async with ClientSession(read, write) as session:
                    init = await session.initialize()
                    self.assertIn(f"Workspace root: {root}", init.instructions or "")
                    info = await session.call_tool("server_info", {})
                    text = "".join(block.text for block in info.content if block.type == "text")
                    self.assertIn("stdio", text)
                    self.assertNotIn(str(root), text)
                    self.assertFalse(info.is_error)


if __name__ == "__main__":
    unittest.main()
