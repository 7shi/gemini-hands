from __future__ import annotations

import asyncio
import json
import os
import socket
import tempfile
import threading
import unittest
import urllib.error
import urllib.request
from pathlib import Path

import uvicorn
from mcp import ClientSession
from mcp.client.streamable_http import streamable_http_client

from gemini_hands.config import parse_config
from gemini_hands.server import http_app


class AcceptanceTests(unittest.TestCase):
    def test_live_mcp_session_can_edit_search_and_run(self) -> None:
        with tempfile.TemporaryDirectory() as home, tempfile.TemporaryDirectory() as workspace:
            os.environ["GEMINI_HANDS_HOME"] = home
            self.addCleanup(os.environ.pop, "GEMINI_HANDS_HOME", None)
            port = _free_port()
            config = parse_config({"connect": "local", "listenPort": port, "holdMs": 2000, "workspace": workspace})
            app, _endpoint, runtime = http_app(config)
            server = uvicorn.Server(uvicorn.Config(app, host="127.0.0.1", port=port, log_level="error"))
            server.install_signal_handlers = lambda: None  # type: ignore[method-assign]
            thread = threading.Thread(target=server.run, daemon=True)
            thread.start()
            self.addCleanup(lambda: setattr(server, "should_exit", True))
            _wait_for_port(port)

            health = json.loads(urllib.request.urlopen(f"http://127.0.0.1:{port}/healthz", timeout=5).read())
            self.assertTrue(health["ok"])
            self.assertTrue(health["tools"])
            icon = urllib.request.urlopen(f"http://127.0.0.1:{port}/icon.png", timeout=5)
            self.assertEqual(icon.headers.get_content_type(), "image/png")

            target = Path(workspace) / "hello.txt"
            image_path = Path(workspace) / "pixel.png"
            from gemini_hands.branding import icon_png

            image_path.write_bytes(icon_png())
            asyncio.run(_exercise(port, target, image_path, Path(workspace).resolve()))

            login = urllib.request.Request(
                f"http://127.0.0.1:{port}/web/login",
                data=f"owner_token={_owner_token(home)}".encode(),
                headers={"Content-Type": "application/x-www-form-urlencoded"},
                method="POST",
            )
            class _NoRedirect(urllib.request.HTTPRedirectHandler):
                def redirect_request(self, req, fp, code, msg, headers, newurl):  # type: ignore[no-untyped-def]
                    return None

            opener = urllib.request.build_opener(_NoRedirect)
            try:
                opener.open(login, timeout=5)
            except urllib.error.HTTPError as error:
                self.assertEqual(error.code, 303)
                cookie = error.headers.get("set-cookie", "")
            else:
                self.fail("login did not redirect")
            self.assertIn("gemini_hands_web", cookie)
            page = urllib.request.Request(f"http://127.0.0.1:{port}/web", headers={"Cookie": cookie.split(";")[0]})
            body = urllib.request.urlopen(page, timeout=5).read().decode()
            self.assertIn("write_file", body)
            self.assertTrue(runtime.activity)


def _owner_token(home: str) -> str:
    import json as jsonlib
    from urllib.parse import quote

    raw = jsonlib.loads(Path(home, "auth.json").read_text(encoding="utf-8"))
    return quote(raw["ownerToken"], safe="")


async def _exercise(port: int, target: Path, image_path: Path, workspace: Path) -> None:
    url = f"http://127.0.0.1:{port}/mcp"
    async with streamable_http_client(url) as (read, write):
        async with ClientSession(read, write) as session:
            init = await session.initialize()
            info = getattr(init, "serverInfo", None) or getattr(init, "server_info")
            assert info.title == "Gemini Hands"
            assert init.instructions and f"Workspace root: {workspace}" in init.instructions
            assert info.icons
            listed = await session.list_tools()
            names = {tool.name for tool in listed.tools}
            assert "edit_file" in names and "grep_search" in names
            written = await session.call_tool("write_file", {"Path": str(target), "Content": "hello space\n"})
            assert not written.is_error
            read_img = await session.call_tool("read_file", {"Path": str(image_path)})
            assert not read_img.is_error
            assert any(getattr(block, "type", "") == "image" for block in read_img.content)
            edited = await session.call_tool("edit_file", {
                "Path": str(target), "Target": "hello", "Replacement": "hi",
            })
            assert not edited.is_error
            found = await session.call_tool("grep_search", {"Path": str(target.parent), "Query": "hi space"})
            assert "hello.txt" in _text(found)
            ran = await session.call_tool("run_command", {
                "CommandLine": "printf from-shell",
                "toolSummary": "Print token",
                "WaitMsBeforeAsync": 1000,
            })
            assert "from-shell" in _text(ran)
            info_text = _text(await session.call_tool("server_info", {}))
            sandbox_mode = json.loads(info_text)["sandbox"]
            refused = await session.call_tool("run_command", {
                "CommandLine": "rm -rf /",
                "toolSummary": "Refuse delete",
                "WaitMsBeforeAsync": 1000,
            })
            if sandbox_mode == "none":
                assert refused.is_error
                assert "Confirm" in _text(refused)
            else:
                # Sandbox is on, so local mode attempts the command. `/` stays read-only.
                assert not refused.is_error
                assert "code 0" not in _text(refused)
                assert sandbox_mode in {"bwrap", "seatbelt"}


def _text(result: object) -> str:
    return "".join(block.text for block in result.content if getattr(block, "type", "") == "text")  # type: ignore[attr-defined]


def _free_port() -> int:
    with socket.socket() as sock:
        sock.bind(("127.0.0.1", 0))
        return int(sock.getsockname()[1])


def _wait_for_port(port: int) -> None:
    import time
    for _ in range(50):
        try:
            with socket.create_connection(("127.0.0.1", port), 0.2):
                return
        except OSError:
            time.sleep(0.1)
    raise RuntimeError(f"server did not listen on {port}")


if __name__ == "__main__":
    unittest.main()
