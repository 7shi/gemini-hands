"""Behavioral parity with the Go native server on main (sandbox, caps, audit, CLI)."""

from __future__ import annotations

import asyncio
import json
import os
import stat
import tempfile
import unittest
from pathlib import Path
from unittest import mock

from mcp.server.mcpserver import MCPServer
from mcp.server.mcpserver.exceptions import ToolError

from gemini_hands import commands, sandbox
from gemini_hands.code_mode import MAX_ERROR_BYTES, MAX_LOG_TOTAL_BYTES, MAX_RESULT_BYTES
from gemini_hands.files import MAX_BYTES, MAX_LINES, read_file
from gemini_hands.i18n import t
from gemini_hands.runtime import MAX_AUDIT_FILE_BYTES, Runtime, _clip
from gemini_hands.sandbox import build_bwrap_args, collect_bwrap_masks, seatbelt_profile
from gemini_hands.shell_path import extract_marked_path, is_minimal_system_path, merge_paths
from gemini_hands.skills import MAX_SKILLS_JSON_BYTES, CapabilityIndex, Skill
from gemini_hands.startup import (
    format_http_startup,
    format_stdio_startup,
    resolve_audit_log,
    stdio_mcp_config,
)
from gemini_hands.tools import cap_tool_output, dispatch, finish_tool, guide_text, mount_tools


class SandboxShapeTests(unittest.TestCase):
    def test_bwrap_args_match_the_go_profile(self) -> None:
        with tempfile.TemporaryDirectory() as base:
            root = Path(base)
            workspace = root / "ws"
            secret_dir = root / "secret-dir"
            workspace.mkdir()
            secret_dir.mkdir()
            secret_file = root / "secret-file"
            audit_file = workspace / "audit.jsonl"
            secret_file.write_text("x\n", encoding="utf-8")
            audit_file.write_text("x\n", encoding="utf-8")
            missing = root / "does-not-exist"
            masks = collect_bwrap_masks(
                str(workspace),
                [str(secret_dir), str(secret_file), str(audit_file), str(missing), str(workspace), str(root)],
            )
            args = build_bwrap_args(str(workspace), masks, "/bin/sh", ["-c", "echo hi"])
            ws = str(workspace.resolve())
            prefix = [
                "--ro-bind", "/", "/",
                "--dev", "/dev",
                "--proc", "/proc",
                "--tmpfs", "/tmp",
                "--setenv", "TMPDIR", "/tmp",
                "--bind", ws, ws,
                "--chdir", ws,
                "--die-with-parent",
            ]
            self.assertEqual(args[: len(prefix)], prefix)
            self.assertEqual(args[-4:], ["--", "/bin/sh", "-c", "echo hi"])
            joined = "\0".join(args)
            self.assertIn("\0".join(["--tmpfs", str(secret_dir.resolve())]), joined)
            self.assertIn("\0".join(["--ro-bind", "/dev/null", str(secret_file.resolve())]), joined)
            self.assertIn("\0".join(["--ro-bind", "/dev/null", str(audit_file.resolve())]), joined)
            self.assertNotIn(str(missing), joined)
            self.assertNotIn("--unshare-net", args)
            self.assertNotIn("--new-session", args)
            self.assertNotIn("--unshare-pid", args)

    def test_tmpfs_is_mounted_before_a_workspace_under_tmp(self) -> None:
        workspace = "/tmp/gemini-hands-ws"
        args = build_bwrap_args(workspace, [], "/bin/sh", ["-c", "pwd"])
        canonical = str(Path(workspace).resolve())
        tmp_at = args.index("--tmpfs")
        bind_at = args.index("--bind")
        self.assertLess(tmp_at, bind_at)
        self.assertEqual(args[bind_at + 1], canonical)

    def test_seatbelt_profile_denies_writes_and_keeps_credentials_last(self) -> None:
        profile = seatbelt_profile("/work/demo", ["/tmp"], ["/home/me/.ssh"])
        self.assertIn("(deny file-write*)", profile)
        self.assertIn('(subpath "/work/demo")', profile)
        self.assertIn("(deny file-read* file-write*", profile)
        self.assertIn(".ssh", profile)
        self.assertNotIn("\n", profile.split("(version 1)", 1)[0])

    def test_env_and_setter_degrade_to_none(self) -> None:
        with tempfile.TemporaryDirectory() as workspace:
            os.environ["GEMINI_HANDS_NO_SANDBOX"] = "1"
            self.addCleanup(os.environ.pop, "GEMINI_HANDS_NO_SANDBOX", None)
            runtime = Runtime(1000, workspace)
            self.assertFalse(runtime.sandbox_active())
            self.assertEqual(runtime.sandbox_mode(), "none")
            runtime.set_sandbox(True)
            self.assertFalse(runtime.sandbox_active())
            self.assertEqual(runtime.sandbox_mode(), "none")

    def test_missing_bwrap_degrades_without_raising(self) -> None:
        sandbox.clear_probe_cache()
        self.addCleanup(sandbox.clear_probe_cache)
        with mock.patch("gemini_hands.sandbox.shutil.which", return_value=None):
            if os.environ.get("GEMINI_HANDS_NO_SANDBOX") == "1":
                self.skipTest("sandbox disabled by the environment")
            self.assertEqual(sandbox.usable_bwrap_path(), "")
            self.assertFalse(sandbox.sandbox_available())
            argv = sandbox.wrap_sandbox_command(["/bin/sh", "-c", "true"], "/tmp", [])
            self.assertEqual(argv, ["/bin/sh", "-c", "true"])


class CommandApprovalTests(unittest.IsolatedAsyncioTestCase):
    async def test_inactive_sandbox_still_refuses_destructive_commands(self) -> None:
        with tempfile.TemporaryDirectory() as workspace:
            runtime = Runtime(1000, workspace)
            runtime.set_sandbox(False)
            session = runtime.session("local")
            with self.assertRaises(ToolError):
                await dispatch(runtime, session, "run_command", {
                    "CommandLine": "rm -rf /",
                    "toolSummary": "Refuse",
                    "WaitMsBeforeAsync": 1000,
                    "Confirm": False,
                })

    async def test_active_sandbox_skips_local_confirm_but_not_web_approval(self) -> None:
        with tempfile.TemporaryDirectory() as workspace:
            runtime = Runtime(1000, workspace)
            runtime._sandbox_enabled = True
            session = runtime.session("local")
            with mock.patch(
                "gemini_hands.commands.wrap_sandbox_command",
                return_value=["/bin/sh", "-c", "printf safe"],
            ):
                text = await dispatch(runtime, session, "run_command", {
                    "CommandLine": "rm -rf /",
                    "toolSummary": "Sandboxed",
                    "WaitMsBeforeAsync": 1000,
                    "Confirm": False,
                })
            self.assertIn("safe", text)
            self.assertIn("code 0", text)

            runtime.require_web_approval = True
            runtime.approval_url = "https://example.test/web"
            with self.assertRaises(ToolError) as caught:
                await dispatch(runtime, session, "run_command", {
                    "CommandLine": "rm -rf /",
                    "toolSummary": "Remote",
                    "WaitMsBeforeAsync": 1000,
                    "Confirm": True,
                })
            self.assertIn("audit page", str(caught.exception))


class AuditAndOutputTests(unittest.TestCase):
    def test_audit_log_is_0600_jsonl_and_rotates_at_the_cap(self) -> None:
        with tempfile.TemporaryDirectory() as directory:
            path = Path(directory) / "sub" / "audit.jsonl"
            runtime = Runtime(1000, directory)
            runtime.set_audit_log(str(path))
            runtime.record("sess-1", "read_file", '{"Path":"/a/中文"}', "内容", False)
            self.assertTrue(path.is_file())
            mode = stat.S_IMODE(path.stat().st_mode)
            self.assertEqual(mode, 0o600)
            record = json.loads(path.read_text(encoding="utf-8").splitlines()[0])
            self.assertEqual(record["tool"], "read_file")
            self.assertEqual(record["session"], "sess-1")
            self.assertIs(record["isError"], False)
            self.assertIn("Path", record["args"])
            clipped = _clip("中" * 600, 500)
            self.assertEqual(len(clipped), 501)

            path.write_bytes(b"x" * 32)
            with mock.patch("gemini_hands.runtime.MAX_AUDIT_FILE_BYTES", 32):
                runtime.record("sess-1", "write_file", "{}", "ok", False)
            self.assertTrue(path.with_name("audit.jsonl.1").is_file())
            self.assertIn('"tool":"write_file"', path.read_text(encoding="utf-8"))
            self.assertLess(MAX_AUDIT_FILE_BYTES, 6 * 1024 * 1024)

    def test_tool_output_cap_is_64_kib(self) -> None:
        text = "a" * (70 * 1024)
        capped = cap_tool_output(text)
        self.assertLessEqual(len(capped.encode("utf-8")), 64 * 1024)
        self.assertIn("truncated at 64 KB", capped)
        self.assertEqual(cap_tool_output("short"), "short")

    def test_notices_are_a_separate_text_block(self) -> None:
        with tempfile.TemporaryDirectory() as directory:
            runtime = Runtime(1000, directory)
            session = runtime.session("s")
            session.notices.append(("other", "Task other finished with code 0."))
            result = finish_tool(runtime, session, "list_dir", {}, "listing")
            self.assertIsInstance(result, list)
            self.assertEqual(result[0].text, "listing")
            self.assertIn("Task other finished", result[1].text)
            self.assertEqual(len(result), 2)

    def test_read_file_names_the_next_offset_and_line(self) -> None:
        with tempfile.TemporaryDirectory() as directory:
            long_line = "x" * 200
            lines = [long_line for _ in range(MAX_LINES + 5)]
            path = Path(directory) / "wide.txt"
            path.write_text("\n".join(lines) + "\n", encoding="utf-8")
            out = read_file(path, None, None, None)
            self.assertIn("ByteOffset", out)
            self.assertIn("StartLine", out)
            self.assertNotIn("\ufffd", out)
            self.assertLessEqual(len(out.splitlines()[1].encode("utf-8")), MAX_BYTES + 10)

    def test_list_skills_json_stays_within_56_kib(self) -> None:
        skills = tuple(
            Skill(f"s{i:04d}", "d" * 120, "/work/" + ("p" * 2000) + f"/{i}")
            for i in range(40)
        )
        index = CapabilityIndex("/work", (), skills, 0, ())
        raw = index.to_json()
        self.assertLessEqual(len(raw.encode("utf-8")), MAX_SKILLS_JSON_BYTES)
        payload = json.loads(raw)
        self.assertGreater(payload["omitted"], 0)
        self.assertLess(len(payload["skills"]), 40)
        self.assertEqual(payload["skills"][0]["name"], "s0000")


class CodeModeBudgetTests(unittest.IsolatedAsyncioTestCase):
    async def test_round_and_sleep_accept_integers(self) -> None:
        with tempfile.TemporaryDirectory() as directory:
            runtime = Runtime(2000, directory)
            session = runtime.session("code")
            raw = await dispatch(runtime, session, "execute", {
                "code": "await sleep(0)\nreturn [round(2), round(2.5), round(1.5)]",
                "yield_time_ms": 3000,
            })
            payload = json.loads(raw)
            self.assertEqual(payload["status"], "completed")
            self.assertEqual(payload["result"], [2, 2, 2])

    async def test_logs_result_and_error_honor_the_go_budgets(self) -> None:
        with tempfile.TemporaryDirectory() as directory:
            runtime = Runtime(2000, directory)
            session = runtime.session("code")
            raw = await dispatch(runtime, session, "execute", {
                "code": "\n".join(f"print('{letter}' * 5000)" for letter in "abcdef") + "\nreturn 'r' * 40000",
                "yield_time_ms": 3000,
            })
            payload = json.loads(raw)
            self.assertEqual(payload["status"], "completed")
            self.assertTrue(payload["logs_truncated"])
            self.assertLessEqual(sum(len(line.encode("utf-8")) for line in payload["logs"]), MAX_LOG_TOTAL_BYTES + 8)
            self.assertTrue(payload["truncated"])
            self.assertIn("24 KB", payload["truncation_note"])
            encoded = json.dumps(payload["result"], ensure_ascii=False)
            self.assertLessEqual(len(encoded.encode("utf-8")), MAX_RESULT_BYTES)

            failed = json.loads(await dispatch(runtime, session, "execute", {
                "code": "raise RuntimeError('e' * 8000)",
                "yield_time_ms": 3000,
            }))
            self.assertEqual(failed["status"], "failed")
            self.assertLessEqual(len(failed["error"].encode("utf-8")), MAX_ERROR_BYTES)
            self.assertTrue(failed["error"].endswith("…"))


class PathAndCliTests(unittest.TestCase):
    def test_login_path_merge_prefers_a_real_path_over_the_system_minimum(self) -> None:
        self.assertTrue(is_minimal_system_path("/usr/bin:/bin"))
        self.assertFalse(is_minimal_system_path("/usr/bin:/home/me/.local/bin"))
        merged = merge_paths("/usr/bin:/bin", ["/opt/extra"], ["/usr/local/bin"])
        self.assertEqual(merged.split(os.pathsep)[0], "/opt/extra")
        self.assertIn("/usr/bin", merged)
        kept = merge_paths("/home/me/bin:/usr/bin", ["/opt/extra"], [])
        self.assertTrue(kept.startswith("/home/me/bin"))
        marked = extract_marked_path("motd\n__GEMINI_HANDS_PATH__/usr/bin:/bin__GEMINI_HANDS_PATH__\n")
        self.assertEqual(marked, "/usr/bin:/bin")

    def test_startup_json_and_help_mention_sandbox_and_audit(self) -> None:
        os.environ["GEMINI_HANDS_HOME"] = tempfile.mkdtemp()
        self.addCleanup(lambda: os.environ.pop("GEMINI_HANDS_HOME", None))
        self.assertEqual(resolve_audit_log("", True), "")
        self.assertEqual(resolve_audit_log("off", False), "")
        custom = resolve_audit_log("/tmp/hands-audit.jsonl", False)
        self.assertEqual(custom, "/tmp/hands-audit.jsonl")
        raw = stdio_mcp_config(
            command="",
            workspace="/work/demo",
            hold_ms=12000,
            disable_audit=True,
            disable_sandbox=True,
        )
        parsed = json.loads(raw)
        entry = parsed["mcpServers"]["gemini-hands"]
        self.assertEqual(entry["command"], "gemini-hands")
        self.assertIn("--no-audit-log", entry["args"])
        self.assertIn("--no-sandbox", entry["args"])
        self.assertIn("12000", entry["args"])
        summary = format_stdio_startup(
            command="gemini-hands",
            workspace="/work/demo",
            hold_ms=45000,
            audit_path="/tmp/audit.jsonl",
            disable_audit=False,
            disable_sandbox=False,
            sandbox_mode="bwrap",
        )
        for needle in ("Workspace: /work/demo", "Sandbox:   bwrap", "Audit log: /tmp/audit.jsonl", "mcpServers", "--audit-log"):
            self.assertIn(needle, summary)
        http = format_http_startup("/work/demo", "none", "", "https://example.ts.net/mcp")
        self.assertIn("Audit log: disabled", http)
        self.assertIn("https://example.ts.net/mcp", http)
        for language in ("en", "zh"):
            help_text = t("cli.help", language=language)
            for needle in ("stdio", "--workspace", "GEMINI_HANDS_NO_SANDBOX", "mcpServers"):
                self.assertIn(needle, help_text)

    def test_tool_annotations_and_manage_task_enum(self) -> None:
        server = MCPServer(name="annotations")
        mount_tools(server, Runtime(500, tempfile.mkdtemp()))
        tools = {tool.name: tool for tool in server._tool_manager.list_tools()}
        read = tools["read_file"].annotations
        self.assertEqual(read.title, "Read File")
        self.assertTrue(read.read_only_hint)
        self.assertFalse(read.destructive_hint)
        self.assertTrue(read.idempotent_hint)
        self.assertFalse(read.open_world_hint)
        run = tools["run_command"].annotations
        self.assertEqual(run.title, "Run Shell Command")
        self.assertFalse(run.read_only_hint)
        self.assertTrue(run.destructive_hint)
        self.assertTrue(run.open_world_hint)
        action = tools["manage_task"].parameters["properties"]["Action"]
        self.assertEqual(action.get("enum"), ["list", "status", "send_input", "kill"])
        self.assertIn("sandbox", guide_text("bwrap"))
        self.assertIn("Confirm true", guide_text("none"))

    def test_help_stdio_prints_flags(self) -> None:
        from io import StringIO

        from gemini_hands.cli import run_help

        buffer = StringIO()
        with mock.patch("sys.stdout", buffer):
            run_help("stdio")
        text = buffer.getvalue()
        self.assertIn("gemini-hands stdio", text)
        self.assertIn("GEMINI_HANDS_NO_SANDBOX", text)
        self.assertIn("mcpServers", text)
        buffer.seek(0)
        buffer.truncate(0)
        with mock.patch("sys.stdout", buffer):
            run_help("serve")
        self.assertIn("gemini-hands serve", buffer.getvalue())


class LiveBwrapTests(unittest.IsolatedAsyncioTestCase):
    async def test_live_bwrap_allows_workspace_writes_and_blocks_the_rest(self) -> None:
        sandbox.clear_probe_cache()
        if os.environ.get("GEMINI_HANDS_NO_SANDBOX") == "1" or not sandbox.sandbox_available():
            self.skipTest("bwrap is not usable in this environment; the server degrades to none")
        secret_home = Path.home() / f".gemini-hands-parity-{os.getpid()}"
        secret_home.mkdir(exist_ok=True)
        self.addCleanup(lambda: _remove_tree(secret_home))
        with tempfile.TemporaryDirectory() as workspace:
            os.environ["GEMINI_HANDS_HOME"] = str(secret_home)
            self.addCleanup(os.environ.pop, "GEMINI_HANDS_HOME", None)
            secret = secret_home / "token.txt"
            secret.write_text("SECRET_123\n", encoding="utf-8")
            runtime = Runtime(5000, workspace)
            self.addCleanup(runtime.kill_all)
            self.assertTrue(runtime.sandbox_active())
            self.assertEqual(runtime.sandbox_mode(), "bwrap")
            session = runtime.session("live")
            inside = await commands.run_command(
                runtime, session, "mkdir -p sub && echo ok > sub/a && rm -rf sub && printf done", False, 5000, False,
            )
            self.assertIn("done", inside)
            self.assertIn("code 0", inside)
            probe = "/tmp/gemini_hands_bwrap_probe"
            virtual = await commands.run_command(
                runtime, session, f"echo virt > {probe} && cat {probe}", False, 5000, False,
            )
            self.assertIn("virt", virtual)
            self.assertFalse(Path(probe).exists())
            outside = Path("/etc") / f"gemini-hands-outside-{os.getpid()}"
            denied = await commands.run_command(
                runtime, session, f"echo no > {outside}", False, 5000, False,
            )
            self.assertFalse(outside.exists())
            self.assertNotIn("code 0", denied)
            hidden = await commands.run_command(
                runtime, session, f"cat {secret}", False, 5000, False,
            )
            self.assertNotIn("SECRET_123", hidden)


def _remove_tree(path: Path) -> None:
    if not path.exists():
        return
    for child in path.iterdir():
        if child.is_file() or child.is_symlink():
            child.unlink()
        else:
            _remove_tree(child)
    path.rmdir()


if __name__ == "__main__":
    unittest.main()
