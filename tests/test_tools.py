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
        self.runtime = Runtime(hold_ms=2000, workspace=self.root)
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

    def test_sessions_of_the_same_client_share_claims(self) -> None:
        path = self.root / "shared.txt"
        first = self.runtime.session("one", "client:gemini")
        asyncio.run(dispatch(self.runtime, first, "write_file", {"Path": str(path), "Content": "a"}))
        later = self.runtime.session("two", "client:gemini")
        asyncio.run(dispatch(self.runtime, later, "edit_file", {
            "Path": str(path), "Target": "a", "Replacement": "b",
        }))
        self.assertEqual(path.read_text(encoding="utf-8"), "b")
        stranger = self.runtime.session("three", "client:other")
        with self.assertRaises(ToolError):
            asyncio.run(dispatch(self.runtime, stranger, "write_file", {
                "Path": str(path), "Content": "c", "Overwrite": True,
            }))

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
        self.assertTrue({"read_file", "run_command", "grep_search", "execute", "list_skills"} <= names)

    def test_read_file_truncates_utf8_on_character_boundary(self) -> None:
        path = self.root / "cjk.txt"
        path.write_text("a" + ("中" * 16000), encoding="utf-8")
        out = read_file(path, None, None, None)
        self.assertIn("Truncated", out)
        self.assertNotIn("\ufffd", out)

    def test_edit_file_preserves_bom_and_rejects_invalid_utf8(self) -> None:
        bom_path = self.root / "bom.txt"
        bom_path.write_bytes(b"\xef\xbb\xbfhello\r\nworld\r\n")
        edit_file(bom_path, "hello", "hi")
        self.assertEqual(bom_path.read_bytes(), b"\xef\xbb\xbfhi\r\nworld\r\n")

        bad_path = self.root / "bad.bin"
        bad_path.write_bytes(b"\xff\xfehello")
        with self.assertRaises(ToolError):
            edit_file(bad_path, "hello", "hi")
        self.assertEqual(bad_path.read_bytes(), b"\xff\xfehello")

    def test_grep_search_handles_invalid_regex_and_skips_oversized_files(self) -> None:
        (self.root / "small.txt").write_text("needle\n", encoding="utf-8")
        with self.assertRaises(ToolError):
            grep_search(self.root, "[unclosed", False, True)
        with mock.patch("gemini_hands.search.MAX_GREP_FILE_BYTES", 3):
            self.assertEqual(grep_search(self.root, "needle", False, False), "No matches")

    def test_killed_background_task_reports_canceled_and_kill_all_stops_running(self) -> None:
        async def scenario() -> tuple[str, int]:
            started = await dispatch(self.runtime, self.session, "run_command", {
                "CommandLine": "sleep 5",
                "toolSummary": "Sleep",
                "WaitMsBeforeAsync": 500,
            })
            task_id = started.split("task id: ", 1)[1].splitlines()[0]
            await dispatch(self.runtime, self.session, "manage_task", {"Action": "kill", "TaskId": task_id})
            await asyncio.sleep(0.1)
            status = await dispatch(self.runtime, self.session, "manage_task", {"Action": "status", "TaskId": task_id})

            await dispatch(self.runtime, self.session, "run_command", {
                "CommandLine": "sleep 5",
                "toolSummary": "Sleep 2",
                "WaitMsBeforeAsync": 500,
            })
            killed = self.runtime.kill_all()
            return status, killed

        status, killed = asyncio.run(scenario())
        self.assertIn("canceled", status.lower())
        self.assertNotIn("code 0", status)
        self.assertGreaterEqual(killed, 1)

    def test_execute_isolates_sessions_hides_internals_and_blocks_escapes(self) -> None:
        other = self.runtime.session("beta")

        async def scenario() -> tuple[dict[str, object], dict[str, object], list[dict[str, object]]]:
            res = json.loads(await dispatch(self.runtime, self.session, "execute", {
                "code": "return json.loads(json.dumps({'ok': True}))",
                "yield_time_ms": 2000,
            }))
            exec_id = res["execution_id"]
            with self.assertRaises(ToolError):
                await dispatch(self.runtime, other, "poll_execution", {"execution_id": exec_id, "yield_time_ms": 500})
            with self.assertRaises(ToolError):
                await dispatch(self.runtime, other, "cancel_execution", {"execution_id": exec_id})
            after_cancel = json.loads(await dispatch(self.runtime, self.session, "cancel_execution", {"execution_id": exec_id}))

            blocked_snippets = [
                "import os\nreturn os.name",
                "return __import__('os').name",
                "return open('/etc/hosts').read()",
                "return tools.read_file.__closure__",
                "return tools._runtime",
                "return (1).__class__",
                "raise SystemExit(2)",
            ]
            blocked_results = []
            for snippet in blocked_snippets:
                blocked_results.append(
                    json.loads(await dispatch(self.runtime, self.session, "execute", {"code": snippet, "yield_time_ms": 2000}))
                )
            return res, after_cancel, blocked_results

        res, after_cancel, blocked_results = asyncio.run(scenario())
        self.assertEqual(res["result"], {"ok": True})
        self.assertEqual(after_cancel["status"], "completed")
        for item in blocked_results:
            self.assertEqual(item["status"], "failed", item)

    def test_execute_blocks_confirm_true_and_string_booleans(self) -> None:
        path = self.root / "flag.txt"
        path.write_text("original", encoding="utf-8")

        async def scenario() -> tuple[dict[str, object], dict[str, object]]:
            confirm_attempt = json.loads(await dispatch(self.runtime, self.session, "execute", {
                "code": (
                    "return await tools.run_command({"
                    "'CommandLine': 'rm -rf /', 'toolSummary': 'bad', "
                    "'WaitMsBeforeAsync': 1000, 'Confirm': True})"
                ),
                "yield_time_ms": 2000,
            }))
            string_bool = json.loads(await dispatch(self.runtime, self.session, "execute", {
                "code": (
                    f"return await tools.write_file({{'Path': {str(path)!r}, "
                    "'Content': 'clobbered', 'Overwrite': 'false'})"
                ),
                "yield_time_ms": 2000,
            }))
            return confirm_attempt, string_bool

        confirm_attempt, string_bool = asyncio.run(scenario())
        self.assertTrue(confirm_attempt["result"]["isError"])
        self.assertIn("Confirm=true", confirm_attempt["result"]["text"])
        self.assertTrue(string_bool["result"]["isError"])
        self.assertIn("boolean", string_bool["result"]["text"])
        self.assertEqual(path.read_text(encoding="utf-8"), "original")

        with self.assertRaises(ToolError):
            asyncio.run(dispatch(self.runtime, self.session, "run_command", {
                "CommandLine": "rm -rf /",
                "toolSummary": "bad bool",
                "WaitMsBeforeAsync": 1000,
                "Confirm": "false",
            }))

    def test_write_and_edit_refuse_fifo_without_blocking_or_replacing(self) -> None:
        import os
        import stat

        from gemini_hands.files import atomic_write

        fifo = self.root / "pipe"
        os.mkfifo(fifo)
        with self.assertRaises(ToolError):
            write_file(fifo, "data", overwrite=True, append=False)
        with self.assertRaises(ToolError):
            write_file(fifo, "data", overwrite=False, append=True)
        with self.assertRaises(ToolError):
            atomic_write(fifo, b"data")
        with self.assertRaises(ToolError):
            edit_file(fifo, "a", "b")
        self.assertTrue(stat.S_ISFIFO(fifo.stat().st_mode))

    def test_read_file_includes_line_numbers_and_edit_file_requires_unique_match(self) -> None:
        path = self.root / "multi.txt"
        path.write_text("dup\nmid\ndup\n", encoding="utf-8")
        out = read_file(path, 2, 3, None)
        self.assertIn("2: mid", out)
        self.assertIn("3: dup", out)

        with self.assertRaises(ToolError) as caught:
            edit_file(path, "dup", "one")
        self.assertIn("ReplaceAll", str(caught.exception))
        self.assertEqual(path.read_text(encoding="utf-8"), "dup\nmid\ndup\n")

        edit_file(path, "dup", "one", replace_all=True)
        self.assertEqual(path.read_text(encoding="utf-8"), "one\nmid\none\n")

    def test_workspace_allowlist_blocks_outside_symlinks_and_sensitive_dirs(self) -> None:
        import os

        with tempfile.TemporaryDirectory() as outside_tmp:
            outside = Path(outside_tmp) / "secret.txt"
            outside.write_text("top-secret", encoding="utf-8")
            with self.assertRaises(ToolError):
                asyncio.run(dispatch(self.runtime, self.session, "read_file", {"Path": str(outside)}))
            with self.assertRaises(ToolError):
                asyncio.run(dispatch(self.runtime, self.session, "write_file", {
                    "Path": str(outside), "Content": "x", "Overwrite": True,
                }))
            with self.assertRaises(ToolError):
                asyncio.run(dispatch(self.runtime, self.session, "list_dir", {"Path": outside_tmp}))
            with self.assertRaises(ToolError):
                asyncio.run(dispatch(self.runtime, self.session, "grep_search", {"Path": outside_tmp, "Query": "secret"}))

            escape_link = self.root / "escape.txt"
            escape_link.symlink_to(outside)
            with self.assertRaises(ToolError):
                asyncio.run(dispatch(self.runtime, self.session, "read_file", {"Path": str(escape_link)}))
            # grep_search inside workspace skips symlinks escaping workspace
            found = asyncio.run(dispatch(self.runtime, self.session, "grep_search", {
                "Path": str(self.root), "Query": "top-secret",
            }))
            self.assertEqual(found, "No matches")

            # Sensitive config dir inside workspace is also denied
            gh_dir = self.root / ".gemini-hands"
            gh_dir.mkdir()
            auth_file = gh_dir / "auth.json"
            auth_file.write_text('{"ownerToken": "secret-token-value"}', encoding="utf-8")
            with mock.patch.dict(os.environ, {"GEMINI_HANDS_HOME": str(gh_dir)}):
                with self.assertRaises(ToolError):
                    asyncio.run(dispatch(self.runtime, self.session, "read_file", {"Path": str(auth_file)}))
                grepped = asyncio.run(dispatch(self.runtime, self.session, "grep_search", {
                    "Path": str(self.root), "Query": "secret-token-value",
                }))
                self.assertEqual(grepped, "No matches")

    def test_execute_infinite_loop_does_not_freeze_server_and_can_be_cancelled(self) -> None:
        async def scenario() -> tuple[dict[str, object], dict[str, object]]:
            started = json.loads(await dispatch(self.runtime, self.session, "execute", {
                "code": "while True:\n    pass\n",
                "yield_time_ms": 200,
            }))
            self.assertEqual(started["status"], "running")
            self.assertTrue(started["running"])
            cancelled = json.loads(await dispatch(self.runtime, self.session, "cancel_execution", {
                "execution_id": started["execution_id"],
            }))
            return started, cancelled

        started, cancelled = asyncio.run(scenario())
        self.assertEqual(started["status"], "running")
        self.assertEqual(cancelled["status"], "cancelled")


if __name__ == "__main__":
    unittest.main()
