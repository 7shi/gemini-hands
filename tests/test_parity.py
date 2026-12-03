"""Behavioral parity with the Go native server on main (sandbox, caps, audit, CLI)."""

from __future__ import annotations

import asyncio
import json
import os
import shutil
import stat
import subprocess
import sys
import tempfile
import unittest
from pathlib import Path
from unittest import mock

from mcp.server.mcpserver import MCPServer
from mcp.server.mcpserver.exceptions import ToolError

from gemini_hands import commands, sandbox
from gemini_hands.code_mode import MAX_ERROR_BYTES, MAX_LOG_TOTAL_BYTES, MAX_RESULT_BYTES
from gemini_hands.files import MAX_BYTES, MAX_LINES, read_file
from gemini_hands.guard import _SENSITIVE_HOME_REL, destructive_reason, is_sensitive_path
from gemini_hands.i18n import t
from gemini_hands.runtime import MAX_AUDIT_FILE_BYTES, Runtime, _clip
from gemini_hands.sandbox import (
    build_bwrap_args,
    collect_bwrap_masks,
    collect_bwrap_readonly,
    personal_deny_paths,
    prepare_sandbox_home,
    safe_ssh_files,
    sandbox_env_overrides,
    seatbelt_profile,
)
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

    def test_seatbelt_profile_denies_ssh_keys_and_allows_safe_configs_and_sandbox_ro(self) -> None:
        canon_vhome = os.path.realpath("/tmp/vhome")
        profile = seatbelt_profile(
            "/work/demo",
            ["/tmp"],
            ["/home/me/.ssh", "/home/me/.gnupg", "/home/me/Documents", "/home/me/Library/Keychains"],
            sandbox_home="/tmp/vhome",
            ssh_meta_dirs=["/home/me/.ssh"],
            allow_read_literals=["/home/me/.ssh/config", "/home/me/.ssh/known_hosts"],
            allow_read_subpaths=["/home/me/.custom_tool"],
            audit_denied=["/home/me/.custom_tool/audit.jsonl"],
        )
        self.assertIn("(deny file-write*)", profile)
        self.assertIn('(subpath "/work/demo")', profile)
        self.assertIn(f'(subpath "{canon_vhome}")', profile)
        self.assertIn(f'(deny file-write* (subpath "{os.path.join(canon_vhome, ".ssh")}"))', profile)
        self.assertIn("(deny file-read* file-write*", profile)
        self.assertIn(".gnupg", profile)
        self.assertIn("Keychains", profile)
        self.assertIn('(literal "/home/me/.ssh")', profile)
        self.assertIn('(literal "/home/me/.ssh/config")', profile)
        self.assertIn('(subpath "/home/me/.custom_tool")', profile)
        audit_at = profile.rfind("(deny file-read* file-write*")
        ro_at = profile.rfind("(allow file-read*")
        self.assertGreater(audit_at, ro_at)
        self.assertIn("audit.jsonl", profile[audit_at:])

    def test_safe_ssh_files_and_personal_deny_paths(self) -> None:
        with tempfile.TemporaryDirectory() as base:
            home = Path(base)
            ssh = home / ".ssh"
            ssh.mkdir(parents=True)
            (ssh / "config").write_text("Host x\n", encoding="utf-8")
            (ssh / "known_hosts").write_text("known\n", encoding="utf-8")
            (ssh / "id_ed25519").write_text("PRIVATE\n", encoding="utf-8")
            safe = safe_ssh_files(str(home))
            joined = "\n".join(safe)
            self.assertIn(str((ssh / "config").resolve()), joined)
            self.assertIn(str((ssh / "known_hosts").resolve()), joined)
            self.assertNotIn("id_ed25519", joined)
            self.assertFalse(any(p.endswith("Documents") for p in personal_deny_paths(str(home), str(home / "Documents" / "proj"))))
            self.assertTrue(any(p.endswith(".zsh_history") for p in personal_deny_paths(str(home), str(home / "code"))))

    def test_prepare_sandbox_home_and_env_overrides(self) -> None:
        with tempfile.TemporaryDirectory() as base:
            real_home = Path(base)
            (real_home / ".ssh").mkdir()
            (real_home / "go").mkdir()
            (real_home / ".gitconfig").write_text("[user]\n\tname = Ada\n", encoding="utf-8")
            (real_home / ".ssh" / "config").write_text("Host demo\n", encoding="utf-8")
            (real_home / ".ssh" / "id_rsa").write_text("PRIVATE\n", encoding="utf-8")
            vhome = prepare_sandbox_home(str(real_home))
            self.addCleanup(lambda: _remove_tree(Path(vhome)))
            self.assertIn("Ada", (Path(vhome) / ".gitconfig").read_text(encoding="utf-8"))
            self.assertIn("Host demo", (Path(vhome) / ".ssh" / "config").read_text(encoding="utf-8"))
            self.assertFalse((Path(vhome) / ".ssh" / "id_rsa").exists())
            env = sandbox_env_overrides(str(real_home), vhome, {"PATH": "/usr/bin"})
            self.assertEqual(env["HOME"], vhome)
            self.assertEqual(env["GOPATH"], str(real_home / "go"))

    def test_bwrap_ssh_config_only_and_other_credentials_masked(self) -> None:
        with tempfile.TemporaryDirectory() as base:
            root = Path(base)
            home = root / "home"
            workspace = home / "ws"
            ssh = home / ".ssh"
            gnupg = home / ".gnupg"
            keys = root / "real-keys"
            custom_ro = home / ".myapp"
            workspace.mkdir(parents=True)
            keys.mkdir()
            gnupg.mkdir()
            custom_ro.mkdir()
            ssh.symlink_to(keys)
            (keys / "config").write_text("Host 6000D\n", encoding="utf-8")
            (keys / "id_rsa").write_text("PRIVATE-KEY\n", encoding="utf-8")
            (keys / "known_hosts").write_text("known\n", encoding="utf-8")
            (gnupg / "secret").write_text("SECRET_GPG\n", encoding="utf-8")
            audit = custom_ro / "audit.jsonl"
            audit.write_text("AUDIT_SECRET\n", encoding="utf-8")
            self._use_home(home)
            masks = collect_bwrap_masks(str(workspace), [str(ssh), str(keys), str(gnupg), str(home / ".aws")])
            masks.extend(collect_bwrap_readonly(str(workspace), safe_ssh_files(str(home))))
            masks.extend(collect_bwrap_readonly(str(workspace), [str(custom_ro)]))
            masks.extend(collect_bwrap_masks(str(workspace), [str(audit)]))
            args = build_bwrap_args(str(workspace), masks, "/bin/sh", ["-c", "true"], sandbox_home=str(root / "vhome"))
            joined = "\0".join(args)
            cfg_real = str((keys / "config").resolve())
            priv_real = str((keys / "id_rsa").resolve())
            self.assertIn("\0".join(["--tmpfs", str(keys.resolve())]), joined)
            self.assertIn("\0".join(["--ro-bind", cfg_real, cfg_real]), joined)
            self.assertNotIn(priv_real, joined)
            self.assertIn("\0".join(["--ro-bind", str(custom_ro.resolve()), str(custom_ro.resolve())]), joined)
            self.assertIn("\0".join(["--ro-bind", "/dev/null", str(audit.resolve())]), joined)

    def test_ssh_stays_on_the_command_guard(self) -> None:
        self.assertIn(".ssh", _SENSITIVE_HOME_REL)
        home = Path.home()
        self.assertTrue(is_sensitive_path(home / ".ssh" / "id_rsa"))
        self.assertIsNotNone(destructive_reason("cat ~/.ssh/id_rsa"))
        self.assertIsNotNone(destructive_reason("echo key >>~/.ssh/authorized_keys"))
        self.assertIsNotNone(destructive_reason("cat ~/.gnupg/secring.gpg"))

    def test_wrap_keeps_safe_ssh_files_only_on_this_platform(self) -> None:
        if os.environ.get("GEMINI_HANDS_NO_SANDBOX") == "1":
            self.skipTest("sandbox disabled by the environment")
        with tempfile.TemporaryDirectory() as base:
            home = Path(base) / "home"
            ws = home / "ws"
            ssh = home / ".ssh"
            gnupg = home / ".gnupg"
            ws.mkdir(parents=True)
            ssh.mkdir(parents=True)
            gnupg.mkdir()
            (ssh / "config").write_text("Host 6000D\n", encoding="utf-8")
            (ssh / "id_ed25519").write_text("PRIVATE\n", encoding="utf-8")
            (gnupg / "secret").write_text("SECRET_GPG\n", encoding="utf-8")
            self._use_home(home)
            if sys.platform == "linux":
                with mock.patch("gemini_hands.sandbox.usable_bwrap_path", return_value="/usr/bin/bwrap"):
                    argv = sandbox.wrap_sandbox_command(["/bin/sh", "-c", "true"], str(ws), [])
                joined = "\0".join(argv)
                self.assertIn("\0".join(["--tmpfs", str(ssh.resolve())]), joined)
                self.assertIn("\0".join(["--ro-bind", str((ssh / "config").resolve()), str((ssh / "config").resolve())]), joined)
                self.assertNotIn("id_ed25519", joined)
                self.assertIn("\0".join(["--tmpfs", str(gnupg.resolve())]), joined)
            elif sys.platform == "darwin":
                with mock.patch("gemini_hands.sandbox._seatbelt_ready", return_value=True):
                    argv = sandbox.wrap_sandbox_command(["/bin/sh", "-c", "true"], str(ws), [])
                profile = argv[2]
                self.assertIn(f'(literal "{(ssh / "config").resolve()}")', profile)
                self.assertNotIn("id_ed25519", profile)
                self.assertIn(f'(subpath "{ssh.resolve()}")', profile)
            else:
                argv = sandbox.wrap_sandbox_command(["/bin/sh", "-c", "true"], str(ws), [])
                self.assertEqual(argv, ["/bin/sh", "-c", "true"])

    def test_nested_macos_seatbelt_degrades_to_none(self) -> None:
        if sys.platform != "darwin":
            self.skipTest("macOS Seatbelt only")
        sandbox.clear_probe_cache()
        self.addCleanup(sandbox.clear_probe_cache)
        if not sandbox.sandbox_available():
            self.skipTest("outer sandbox-exec unavailable")
        code = (
            "import asyncio, tempfile\n"
            "from gemini_hands import commands, sandbox\n"
            "from gemini_hands.runtime import Runtime\n"
            "sandbox.clear_probe_cache()\n"
            "assert not sandbox.sandbox_available()\n"
            "with tempfile.TemporaryDirectory() as ws:\n"
            "    rt = Runtime(3000, ws)\n"
            "    assert rt.sandbox_mode() == 'none'\n"
            "    out = asyncio.run(commands.run_command(rt, rt.session('s'), 'echo NESTED_PY_OK', False, 3000, False))\n"
            "    assert 'NESTED_PY_OK' in out\n"
        )
        completed = subprocess.run(
            [sandbox.SANDBOX_EXEC, "-p", "(version 1)\n(allow default)\n", sys.executable, "-c", code],
            capture_output=True,
            text=True,
            timeout=15,
            check=False,
        )
        self.assertEqual(completed.returncode, 0, completed.stdout + completed.stderr)

    def _use_home(self, home: Path) -> None:
        old_home = os.environ.get("HOME")
        old_hands = os.environ.pop("GEMINI_HANDS_HOME", None)
        old_space = os.environ.pop("GEMINI_SPACE_HOME", None)
        os.environ["HOME"] = str(home)

        def restore() -> None:
            if old_home is None:
                os.environ.pop("HOME", None)
            else:
                os.environ["HOME"] = old_home
            if old_hands is None:
                os.environ.pop("GEMINI_HANDS_HOME", None)
            else:
                os.environ["GEMINI_HANDS_HOME"] = old_hands
            if old_space is None:
                os.environ.pop("GEMINI_SPACE_HOME", None)
            else:
                os.environ["GEMINI_SPACE_HOME"] = old_space

        self.addCleanup(restore)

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
        with mock.patch("gemini_hands.sandbox.sys.platform", "linux"), mock.patch("gemini_hands.sandbox.shutil.which", return_value=None):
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
        if sys.platform != "linux":
            self.skipTest("bwrap is Linux-only")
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

    async def test_live_bwrap_virtual_home_ssh_config_and_sandbox_ro(self) -> None:
        if sys.platform != "linux":
            self.skipTest("bwrap is Linux-only")
        sandbox.clear_probe_cache()
        if os.environ.get("GEMINI_HANDS_NO_SANDBOX") == "1" or not sandbox.sandbox_available():
            self.skipTest("bwrap unavailable")
        with tempfile.TemporaryDirectory() as base:
            home = Path(base) / "home"
            ws = Path(base) / "ws"
            ssh = home / ".ssh"
            gnupg = home / ".gnupg"
            custom_ro = home / ".myapp"
            for d in (ws, ssh, gnupg, custom_ro):
                d.mkdir(parents=True, mode=0o700)
            (home / ".gitconfig").write_text("[user]\n\tname = BwrapUser\n", encoding="utf-8")
            (ssh / "config").write_text("Host 6000D\n  HostName 127.0.0.1\n", encoding="utf-8")
            (ssh / "known_hosts").write_text("known\n", encoding="utf-8")
            (ssh / "id_rsa").write_text("PRIVATE-KEY\n", encoding="utf-8")
            (gnupg / "secret").write_text("SECRET_GPG\n", encoding="utf-8")
            (custom_ro / "cfg.ini").write_text("RO_OK\n", encoding="utf-8")
            old_home = os.environ.get("HOME")
            os.environ["HOME"] = str(home)
            self.addCleanup(lambda: os.environ.__setitem__("HOME", old_home) if old_home is not None else os.environ.pop("HOME", None))
            runtime = Runtime(5000, str(ws))
            runtime.set_sandbox_read_only([str(custom_ro)])
            self.addCleanup(runtime.kill_all)
            session = runtime.session("bwrap-a1")
            out = await commands.run_command(
                runtime,
                session,
                "; ".join([
                    'mkdir -p "$HOME/.x" && echo vok > "$HOME/.x/a" && cat "$HOME/.x/a"',
                    f"cat {_sh(ssh / 'config')}",
                    f"cat {_sh(custom_ro / 'cfg.ini')}",
                    f"cat {_sh(ssh / 'id_rsa')} || echo KEY_HIDDEN",
                    f"cat {_sh(gnupg / 'secret')} || echo GPG_HIDDEN",
                ]),
                False, 5000, False,
            )
            self.assertIn("vok", out)
            self.assertIn("Host 6000D", out)
            self.assertIn("RO_OK", out)
            self.assertIn("KEY_HIDDEN", out)
            self.assertIn("GPG_HIDDEN", out)
            self.assertNotIn("PRIVATE-KEY", out)
            self.assertNotIn("SECRET_GPG", out)


def _deny_rule_before(profile: str, needle: str) -> str:
    index = profile.index(needle)
    last = profile.rfind("(deny ", 0, index)
    if last < 0:
        raise AssertionError(f"no deny rule before {needle}")
    return profile[last:]


def _sh(path: Path) -> str:
    return "'" + str(path).replace("'", "'\\''") + "'"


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
