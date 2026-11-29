from __future__ import annotations

import sys
import unittest

from mcp import ClientSession
from mcp.client.stdio import StdioServerParameters, stdio_client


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


if __name__ == "__main__":
    unittest.main()
