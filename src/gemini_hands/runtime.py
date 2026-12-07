from __future__ import annotations

import asyncio
import json
import os
import secrets
import shutil
import signal
import threading
import time
from dataclasses import dataclass, field
from datetime import datetime
from pathlib import Path

from mcp.server.mcpserver.exceptions import ToolError

from gemini_hands.guard import destructive_reason, is_sensitive_path, refuse_destructive
from gemini_hands.sandbox import backend_name, normalize_readonly_paths, prepare_sandbox_home, sandbox_available

__all__ = ["Activity", "Approval", "Runtime", "Session", "Task", "destructive_reason", "refuse_destructive"]

MAX_ACTIVITY = 200
MAX_DONE_TASKS = 20
MAX_LOCKS = 512
MAX_APPROVALS = 64
APPROVAL_TTL_SECONDS = 5 * 60
SESSION_IDLE_SECONDS = 2 * 60 * 60
MAX_AUDIT_FILE_BYTES = 5 * 1024 * 1024


@dataclass
class Activity:
    at: str
    session_id: str
    tool: str
    args: str
    output: str
    is_error: bool


@dataclass
class Approval:
    approval_id: str
    session_id: str
    command: str
    reason: str
    created_at: str
    expires_at: float
    approved: bool = False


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
    owner: str = ""
    step: int = 0
    last_seen: float = field(default_factory=time.monotonic)

    def next_step(self) -> int:
        self.step += 1
        return self.step

    def busy(self) -> bool:
        return any(task.status == "RUNNING" for task in self.tasks.values())

    def claim_owner(self) -> str:
        """Who a claim belongs to: the authenticated client, else this session alone."""
        return self.owner or self.session_id


class Runtime:
    def __init__(
        self,
        hold_ms: int,
        workspace: Path | str | None = None,
        *,
        require_web_approval: bool = False,
        approval_url: str | None = None,
    ) -> None:
        self.hold_ms = hold_ms
        self.workspace = Path(workspace).expanduser() if workspace else Path.home()
        self.require_web_approval = require_web_approval
        self.approval_url = approval_url
        self.sessions: dict[str, Session] = {}
        self.activity: list[Activity] = []
        self.executions: dict[str, object] = {}
        self.approvals: dict[str, Approval] = {}
        self._locks: dict[str, threading.Lock] = {}
        self._guard = threading.Lock()
        self._capability = None
        self._cap_lock = threading.Lock()
        self._sandbox_enabled = sandbox_available()
        self._sandbox_home = ""
        self._sandbox_ro: list[str] = []
        self._audit_path = ""
        self._audit_file_lock = threading.Lock()
        self._closers: list = []

    def session(self, session_id: str, owner: str | None = None) -> Session:
        """Return the runtime session for an MCP session id.

        owner names the authenticated client behind the request. Sessions with the same
        owner share their write claims: Gemini opens a new MCP session for each batch of
        tool calls within one conversation and leaves the old ones open, so claims held
        per MCP session would block the conversation's own later edits.
        """
        now = time.monotonic()
        with self._guard:
            self._drop_idle_sessions(now, keep=session_id)
            found = self.sessions.get(session_id)
            if found is None:
                found = Session(session_id)
                self.sessions[session_id] = found
            if owner:
                found.owner = owner
            found.last_seen = now
            return found

    def sandbox_active(self) -> bool:
        with self._guard:
            return self._sandbox_enabled

    def set_sandbox(self, enabled: bool) -> None:
        """Enable OS sandboxing only when this machine can actually apply it."""
        with self._guard:
            self._sandbox_enabled = bool(enabled) and sandbox_available()

    def sandbox_mode(self) -> str:
        if self.sandbox_active():
            return backend_name()
        return "none"

    def set_audit_log(self, path: str) -> None:
        with self._guard:
            self._audit_path = path.strip()

    def audit_denied_paths(self) -> list[str]:
        with self._guard:
            path = self._audit_path
        if not path:
            return []
        return [path, path + ".1"]

    def set_sandbox_read_only(self, paths: list[str]) -> None:
        norm = normalize_readonly_paths(paths)
        with self._guard:
            self._sandbox_ro = norm

    def sandbox_read_only(self) -> list[str]:
        with self._guard:
            return list(self._sandbox_ro)

    def sandbox_home(self) -> str:
        with self._guard:
            if not self._sandbox_enabled:
                return ""
            if self._sandbox_home:
                return self._sandbox_home
        created = prepare_sandbox_home(str(Path.home()))
        with self._guard:
            if not self._sandbox_enabled:
                shutil.rmtree(created, ignore_errors=True)
                return ""
            if not self._sandbox_home:
                self._sandbox_home = created
                return created
            shutil.rmtree(created, ignore_errors=True)
            return self._sandbox_home

    def on_close(self, fn) -> None:
        if fn is None:
            return
        with self._guard:
            self._closers.append(fn)

    def workspace_root(self) -> Path:
        return _canonical(self.workspace.expanduser())

    def capability_index(self):
        """Return the cached skill and convention index, rebuilding when files change.

        Ordinary tool calls must not use this. ``instructions`` reads it once at
        startup, and ``list_skills`` reads it again. A matching mtime stamp skips
        the frontmatter parse.
        """
        from gemini_hands.skills import scan, stamp

        with self._cap_lock:
            root = self.workspace_root()
            current = stamp(root, self.ensure_allowed_path)
            if self._capability is None or self._capability.stamp != current:
                self._capability = scan(root, self.ensure_allowed_path)
            return self._capability

    def is_path_allowed(self, path: Path) -> bool:
        try:
            self.ensure_allowed_path(path)
        except ToolError:
            return False
        return True

    def ensure_allowed_path(self, path: Path) -> Path:
        """Ensure ``path`` resolves inside ``self.workspace`` and outside sensitive credential dirs."""
        resolved = _canonical(path)
        raw_norm = Path(os.path.normpath(str(path)))
        if is_sensitive_path(resolved) or is_sensitive_path(raw_norm):
            raise ToolError(f"Access to sensitive path {path} is denied")
        root = self.workspace_root()
        if resolved != root and not _is_within(resolved, root):
            raise ToolError(f"Path {path} is outside the configured workspace ({root})")
        return resolved

    def lock(self, path: Path) -> threading.Lock:
        key = str(_canonical(path))
        with self._guard:
            found = self._locks.get(key)
            if found is None:
                if len(self._locks) >= MAX_LOCKS:
                    stale = [k for k, lk in self._locks.items() if not lk.locked()]
                    for k in stale[: len(self._locks) - MAX_LOCKS + 1]:
                        del self._locks[k]
                found = threading.Lock()
                self._locks[key] = found
            return found

    def ensure_claim(self, session: Session, path: Path) -> None:
        target = _canonical(path)
        with self._guard:
            owner = session.claim_owner()
            for other in self.sessions.values():
                if other.session_id == session.session_id or other.claim_owner() == owner:
                    continue
                for claimed in other.claims:
                    if target == claimed or _is_within(target, claimed) or _is_within(claimed, target):
                        raise ToolError(
                            f"{path} is claimed by another Gemini session ({other.session_id}). "
                            "Work in a different directory, or wait until that session finishes."
                        )
            session.claims.add(target)

    def request_approval(self, session_id: str, command: str, reason: str) -> Approval:
        now = time.time()
        with self._guard:
            self._prune_approvals(now)
            for item in self.approvals.values():
                if item.session_id == session_id and item.command == command and not item.approved:
                    return item
            if len(self.approvals) >= MAX_APPROVALS:
                oldest = next(iter(self.approvals))
                del self.approvals[oldest]
            approval = Approval(
                approval_id=secrets.token_urlsafe(9),
                session_id=session_id,
                command=command,
                reason=reason,
                created_at=time.strftime("%H:%M:%S"),
                expires_at=now + APPROVAL_TTL_SECONDS,
            )
            self.approvals[approval.approval_id] = approval
            return approval

    def consume_approval(self, session_id: str, command: str) -> bool:
        now = time.time()
        with self._guard:
            self._prune_approvals(now)
            for key, item in list(self.approvals.items()):
                if item.session_id == session_id and item.command == command and item.approved:
                    del self.approvals[key]
                    return True
            return False

    def pending_approvals(self) -> list[Approval]:
        now = time.time()
        with self._guard:
            self._prune_approvals(now)
            return [item for item in self.approvals.values() if not item.approved]

    def decide_approval(self, approval_id: str, *, approve: bool) -> bool:
        now = time.time()
        with self._guard:
            self._prune_approvals(now)
            item = self.approvals.get(approval_id)
            if item is None:
                return False
            if approve:
                item.approved = True
                item.expires_at = now + APPROVAL_TTL_SECONDS
            else:
                del self.approvals[approval_id]
            return True

    def _prune_approvals(self, now: float) -> None:
        expired = [key for key, item in self.approvals.items() if item.expires_at < now]
        for key in expired:
            del self.approvals[key]

    def remember_task(self, session: Session, task: Task) -> None:
        """Keep a backgrounded task, dropping the oldest finished ones."""
        session.tasks[task.task_id] = task
        finished = [key for key, item in session.tasks.items() if item.done.is_set() and item.status != "RUNNING"]
        for key in finished[: max(0, len(finished) - MAX_DONE_TASKS)]:
            del session.tasks[key]

    def record(self, session_id: str, tool: str, args: object, output: str, is_error: bool) -> None:
        clipped_args = _clip(args if isinstance(args, str) else repr(args), 500)
        clipped_out = _clip(output, 1500)
        self.activity.append(
            Activity(
                at=time.strftime("%H:%M:%S"),
                session_id=session_id,
                tool=tool,
                args=clipped_args,
                output=clipped_out,
                is_error=is_error,
            )
        )
        if len(self.activity) > MAX_ACTIVITY:
            del self.activity[: len(self.activity) - MAX_ACTIVITY]
        with self._guard:
            audit_path = self._audit_path
        if audit_path:
            self._append_audit_line(audit_path, session_id, tool, clipped_args, clipped_out, is_error)

    def take_notices(self, session: Session, skip_task: str | None = None) -> str:
        """Return pending "task finished" notices once.

        A notice for ``skip_task`` is dropped silently: the caller is already
        returning that task's result.
        """
        lines = [text for task_id, text in session.notices if task_id != skip_task]
        session.notices = []
        if not lines:
            return ""
        return "\n\n" + "\n\n".join(lines)

    def running_tasks(self) -> list[Task]:
        found: list[Task] = []
        for session in list(self.sessions.values()):
            for task in list(session.tasks.values()):
                if task.status == "RUNNING":
                    found.append(task)
        return found

    def kill_task(self, task: Task) -> None:
        _kill_process(task.process)
        task.status = "CANCELED"

    def kill_all(self) -> int:
        """Kill every command and code-mode worker this server started."""
        killed = 0
        for task in self.running_tasks():
            self.kill_task(task)
            killed += 1
        for item in list(self.executions.values()):
            proc = getattr(item, "process", None)
            if proc is not None and getattr(proc, "returncode", None) is None:
                _kill_process(proc)
                killed += 1
            if getattr(item, "status", "") == "running":
                item.status = "cancelled"  # type: ignore[attr-defined]
                done = getattr(item, "done", None)
                if done is not None:
                    done.set()
        with self._guard:
            closers = list(self._closers)
            sb_home = self._sandbox_home
            self._sandbox_home = ""
        for fn in closers:
            fn()
        if sb_home:
            shutil.rmtree(sb_home, ignore_errors=True)
        return killed

    def _append_audit_line(
        self,
        path: str,
        session_id: str,
        tool: str,
        args: str,
        output: str,
        is_error: bool,
    ) -> None:
        payload = {
            "ts": datetime.now().astimezone().isoformat(timespec="seconds"),
            "session": session_id,
            "tool": tool,
            "args": args,
            "output": output,
            "isError": is_error,
        }
        try:
            line = _audit_json(payload) + "\n"
        except (TypeError, ValueError):
            return
        with self._audit_file_lock:
            try:
                directory = os.path.dirname(path) or "."
                os.makedirs(directory, mode=0o700, exist_ok=True)
                try:
                    if os.path.getsize(path) >= MAX_AUDIT_FILE_BYTES:
                        os.replace(path, path + ".1")
                except FileNotFoundError:
                    pass
                fd = os.open(path, os.O_APPEND | os.O_CREAT | os.O_WRONLY, 0o600)
                try:
                    os.write(fd, line.encode("utf-8"))
                finally:
                    os.close(fd)
                os.chmod(path, 0o600)
            except OSError:
                return

    def _drop_idle_sessions(self, now: float, keep: str) -> None:
        running = {
            getattr(item, "session_id", None)
            for item in self.executions.values()
            if getattr(item, "status", "") == "running"
        }
        for session_id, session in list(self.sessions.items()):
            if session_id == keep or session_id in running or session.busy():
                continue
            if now - session.last_seen > SESSION_IDLE_SECONDS:
                del self.sessions[session_id]


def _kill_process(proc: asyncio.subprocess.Process) -> None:
    if proc.returncode is None and proc.pid:
        try:
            os.killpg(proc.pid, signal.SIGKILL)
        except ProcessLookupError:
            pass
        except PermissionError:
            proc.kill()


def _canonical(path: Path) -> Path:
    try:
        return path.resolve(strict=False)
    except (OSError, RuntimeError):
        return Path(os.path.normpath(path))


def _is_within(path: Path, parent: Path) -> bool:
    try:
        path.relative_to(parent)
    except ValueError:
        return False
    return True


def _clip(text: str, limit: int) -> str:
    if limit <= 0:
        return ""
    if len(text) <= limit:
        return text
    return text[:limit] + "…"


def _audit_json(payload: dict[str, object]) -> str:
    """Compact JSON with the same HTML escapes as Go's encoding/json."""
    raw = json.dumps(payload, ensure_ascii=True, separators=(",", ":"))
    return raw.replace("&", r"\u0026").replace("<", r"\u003c").replace(">", r"\u003e")
