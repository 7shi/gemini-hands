from __future__ import annotations

import asyncio
import json
import tempfile
import unittest
from pathlib import Path
from unittest import mock

from mcp.server.mcpserver.exceptions import ToolError
from mcp.server.mcpserver.server import MCPServer

from gemini_hands.files import edit_file, read_file, write_file
from gemini_hands.runtime import Runtime, refuse_destructive
from gemini_hands.search import find_by_name, grep_search, list_dir
from gemini_hands.tools import dispatch, mount_tools


class FileToolTests(unittest.TestCase):
    def setUp(self) -> None:
        self.tmp = tempfile.TemporaryDirectory()
        self.root = Path(self.tmp.name)
        self.runtime = Runtime(hold_ms=2000)
        self.session = self.runtime.session("alpha")

    def tearDown(self) -> None:
        self.tmp.cleanup()

    def test_write_read_edit_round_trip(self) -> None:
        path = self.root / "note.txt"
        asyncio.run(dispatch(self.runtime, self.session, "write_file", {"Path": str(path), "Content": "alpha\n"}))
        text = read_file(path, None, None, None)
        self.assertIn("alpha", text)
        edit_file(path, "alpha", "beta")
        self.assertEqual(path.read_text(encoding="utf-8"), "beta\n")

    def test_write_refuses_an_existing_file_until_overwrite(self) -> None:
        path = self.root / "note.txt"
        write_file(path, "one", False, False)
        with self.assertRaises(ToolError):
            write_file(path, "two", False, False)
        write_file(path, "two", True, False)
        self.assertEqual(path.read_text(encoding="utf-8"), "two")

    def test_read_rejects_a_relative_path(self) -> None:
        with self.assertRaises(ToolError):
            asyncio.run(dispatch(self.runtime, self.session, "read_file", {"Path": "note.txt"}))

    def test_search_tools_skip_vendor_directories(self) -> None:
        (self.root / "src").mkdir()
        (self.root / "src" / "app.py").write_text("needle = 1\n", encoding="utf-8")
        (self.root / "node_modules").mkdir()
        (self.root / "node_modules" / "app.py").write_text("needle = 2\n", encoding="utf-8")
        listing = list_dir(self.root)
        self.assertIn("src/", listing)
        found = grep_search(self.root, "needle", False, False)
        self.assertIn("src/app.py", found)
        self.assertNotIn("node_modules", found)
        names = find_by_name(self.root, "*.py")
        self.assertIn("src/app.py", names)
        self.assertNotIn("node_modules", names)

    def test_a_claimed_file_blocks_the_other_session(self) -> None:
        path = self.root / "shared.txt"
        asyncio.run(dispatch(self.runtime, self.session, "write_file", {"Path": str(path), "Content": "a"}))
        other = self.runtime.session("beta")
        with self.assertRaises(ToolError):
            asyncio.run(dispatch(self.runtime, other, "edit_file", {
                "Path": str(path), "Target": "a", "Replacement": "b",
            }))
        self.assertEqual(path.read_text(encoding="utf-8"), "a")

    def test_os_errors_become_readable_tool_errors(self) -> None:
        path = self.root / "blocked.txt"
        denial = OSError(30, "Read-only file system", str(path))
        with mock.patch("gemini_hands.files.write_file", side_effect=denial):
            with self.assertRaises(ToolError) as caught:
                asyncio.run(dispatch(self.runtime, self.session, "write_file", {
                    "Path": str(path), "Content": "x",
                }))
        message = str(caught.exception)
        self.assertIn("write_file failed: Read-only file system", message)
        self.assertIn(str(path), message)
        self.assertIn("not writable by this process", message)

    def test_destructive_commands_require_confirmation(self) -> None:
        with self.assertRaises(ToolError):
            refuse_destructive("rm -rf /", False)
        refuse_destructive("rm -rf /", True)

    def test_command_starts_in_the_configured_workspace(self) -> None:
        self.runtime.workspace = self.root
        text = asyncio.run(dispatch(self.runtime, self.session, "run_command", {
            "CommandLine": "pwd",
            "toolSummary": "Print cwd",
            "WaitMsBeforeAsync": 5000,
        }))
        self.assertIn(str(self.root), text)

    def test_command_returns_output_when_it_finishes(self) -> None:
        text = asyncio.run(dispatch(self.runtime, self.session, "run_command", {
            "CommandLine": "printf ready",
            "toolSummary": "Print ready",
            "WaitMsBeforeAsync": 5000,
        }))
        self.assertIn("ready", text)
        self.assertIn("code 0", text)

    def test_long_command_returns_a_task_and_status_collects_it(self) -> None:
        async def scenario() -> tuple[str, str]:
            started = await dispatch(self.runtime, self.session, "run_command", {
                "CommandLine": "sleep 0.8; printf done",
                "toolSummary": "Short sleep",
                "WaitMsBeforeAsync": 500,
            })
            task_id = started.split("task id: ", 1)[1].splitlines()[0]
            finished = await dispatch(self.runtime, self.session, "manage_task", {
                "Action": "status",
                "TaskId": task_id,
            })
            return started, finished

        started, finished = asyncio.run(scenario())
        self.assertIn("task id:", started)
        self.assertIn("done", finished)
        self.assertIn("code 0", finished)

    def test_execute_can_read_a_file_it_just_wrote(self) -> None:
        path = self.root / "from-code.txt"
        raw = asyncio.run(dispatch(self.runtime, self.session, "execute", {
            "code": (
                f"await tools.write_file({{'Path': {str(path)!r}, 'Content': 'from code'}})\n"
                f"found = await tools.read_file({{'Path': {str(path)!r}}})\n"
                "return found['text']\n"
            ),
            "yield_time_ms": 3000,
        }))
        payload = json.loads(raw)
        self.assertEqual(payload["status"], "completed")
        self.assertIn("from code", payload["result"])

    def test_tool_schemas_drop_keywords_gemini_rejects(self) -> None:
        server = MCPServer(name="schema-check")
        mount_tools(server, Runtime(500))
        names = set()
        for tool in server._tool_manager.list_tools():
            names.add(tool.name)
            blob = json.dumps(tool.parameters)
            self.assertNotIn("additionalProperties", blob)
            self.assertNotIn("$defs", blob)
            self.assertNotIn("$schema", blob)
        self.assertTrue({"read_file", "run_command", "grep_search", "execute"} <= names)


if __name__ == "__main__":
    unittest.main()
