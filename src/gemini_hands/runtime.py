from __future__ import annotations

import asyncio
import os
import signal
import threading
import time
from dataclasses import dataclass, field
from pathlib import Path

from mcp.server.mcpserver.exceptions import ToolError

MAX_ACTIVITY = 200
DESTRUCTIVE_NEEDLES = (
    "mkfs",
    "shutdown",
    "reboot",
    "halt",
    "diskutil erase",
    "dd ",
)


@dataclass
class Activity:
    at: str
    session_id: str
    tool: str
    args: str
    output: str
    is_error: bool


@dataclass
class Task:
    task_id: str
    command: str
    process: asyncio.subprocess.Process
    output: bytearray = field(default_factory=bytearray)
    status: str = "RUNNING"
    exit_code: int | None = None
    backgrounded: bool = False
    done: asyncio.Event = field(default_factory=asyncio.Event)


@dataclass
class Session:
    session_id: str
    tasks: dict[str, Task] = field(default_factory=dict)
    notices: list[tuple[str, str]] = field(default_factory=list)
    claims: set[Path] = field(default_factory=set)
    step: int = 0

    def next_step(self) -> int:
        self.step += 1
        return self.step


class Runtime:
    def __init__(self, hold_ms: int, workspace: Path | str | None = None) -> None:
        self.hold_ms = hold_ms
        self.workspace = Path(workspace).expanduser() if workspace else Path.home()
        self.sessions: dict[str, Session] = {}
        self.activity: list[Activity] = []
        self.executions: dict[str, object] = {}
        self._locks: dict[str, threading.Lock] = {}
        self._guard = threading.Lock()

    def session(self, session_id: str) -> Session:
        with self._guard:
            found = self.sessions.get(session_id)
            if found is None:
                found = Session(session_id)
                self.sessions[session_id] = found
            return found

    def lock(self, path: Path) -> threading.Lock:
        key = str(path)
        with self._guard:
            found = self._locks.get(key)
            if found is None:
                found = threading.Lock()
                self._locks[key] = found
            return found

    def ensure_claim(self, session: Session, path: Path) -> None:
        for other in self.sessions.values():
            if other.session_id == session.session_id:
                continue
            for claimed in other.claims:
                if path == claimed or _is_within(path, claimed) or _is_within(claimed, path):
                    raise ToolError(
                        f"{path} is claimed by another Gemini session ({other.session_id}). "
                        "Work in a different directory, or wait until that session finishes."
                    )
        session.claims.add(path)

    def record(self, session_id: str, tool: str, args: object, output: str, is_error: bool) -> None:
        self.activity.append(
            Activity(
                at=time.strftime("%H:%M:%S"),
                session_id=session_id,
                tool=tool,
                args=_clip(repr(args), 500),
                output=_clip(output, 1500),
                is_error=is_error,
            )
        )
        if len(self.activity) > MAX_ACTIVITY:
            del self.activity[: len(self.activity) - MAX_ACTIVITY]

    def take_notices(self, session: Session, skip_task: str | None = None) -> str:
        kept: list[tuple[str, str]] = []
        lines: list[str] = []
        for task_id, text in session.notices:
            if task_id == skip_task:
                continue
            lines.append(text)
        session.notices = kept
        if not lines:
            return ""
        return "\n\n" + "\n\n".join(lines)

    def running_tasks(self) -> list[Task]:
        found: list[Task] = []
        for session in self.sessions.values():
            for task in session.tasks.values():
                if task.status == "RUNNING":
                    found.append(task)
        return found

    def kill_task(self, task: Task) -> None:
        proc = task.process
        if proc.returncode is None and proc.pid:
            try:
                os.killpg(proc.pid, signal.SIGKILL)
            except ProcessLookupError:
                proc.kill()
        task.status = "CANCELED"


def refuse_destructive(command: str, confirm: bool) -> None:
    if confirm:
        return
    lowered = command.lower()
    if any(needle in lowered for needle in DESTRUCTIVE_NEEDLES):
        _refuse(command)
    if "rm" in lowered and any(flag in lowered for flag in ("-rf", "-fr", "--recursive")):
        if any(target in command for target in (" /", " ~", " *", "\t/", " $HOME")):
            _refuse(command)


def _refuse(command: str) -> None:
    raise ToolError(
        "Refused a destructive command. Ask the user in the chat, then retry the same "
        f"command with Confirm set to true. Command: {command}"
    )


def _is_within(path: Path, parent: Path) -> bool:
    try:
        path.relative_to(parent)
    except ValueError:
        return False
    return True


def _clip(text: str, limit: int) -> str:
    if len(text) <= limit:
        return text
    return text[:limit] + "…"
