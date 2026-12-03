from __future__ import annotations

import asyncio
import os
from pathlib import Path

from mcp.server.mcpserver.exceptions import ToolError

from gemini_hands.runtime import Runtime, Session, Task, destructive_reason, refuse_destructive
from gemini_hands.sandbox import sandbox_env_overrides, wrap_sandbox_command
from gemini_hands.shell_path import merge_env_path

MAX_RETURN_BYTES = 10_240
SHELL = "/bin/zsh" if Path("/bin/zsh").exists() else "/bin/sh"


async def run_command(
    runtime: Runtime,
    session: Session,
    command: str,
    is_daemon: bool,
    wait_ms: int,
    confirm: bool,
) -> str:
    if not command.strip():
        raise ToolError("CommandLine is required")
    _check_command_approval(runtime, session, command, confirm)
    clamped = min(10_000, max(500, wait_ms))
    hold = clamped if is_daemon or wait_ms <= 500 else max(clamped, runtime.hold_ms)
    step = session.next_step()
    task_id = f"{session.session_id}/task-{step}"
    workspace = _workspace(runtime)
    argv = [SHELL, "-c", command]
    sb_home = ""
    if runtime.sandbox_active():
        sb_home = runtime.sandbox_home()
        argv = wrap_sandbox_command(
            argv,
            str(workspace),
            runtime.audit_denied_paths(),
            sandbox_home=sb_home,
            extra_ro=runtime.sandbox_read_only(),
        )
    process = await asyncio.create_subprocess_exec(
        *argv,
        cwd=str(workspace),
        env=_env(workspace, sb_home),
        stdin=asyncio.subprocess.PIPE,
        stdout=asyncio.subprocess.PIPE,
        stderr=asyncio.subprocess.STDOUT,
        start_new_session=True,
    )
    task = Task(task_id=task_id, command=command, process=process)
    runtime.remember_task(session, task)
    pump = asyncio.create_task(_pump(task, session))
    try:
        await asyncio.wait_for(task.done.wait(), timeout=hold / 1000)
    except TimeoutError:
        task.backgrounded = True
        runtime.remember_task(session, task)
        preview = _tail(task.output)
        return (
            f"Tool is running as a background task with task id: {task_id}\n"
            f"Log output:\n{preview}\n"
            f'Call manage_task with Action "status" and TaskId "{task_id}" to wait for it.'
        )
    await pump
    session.tasks.pop(task_id, None)
    if task.status == "CANCELED":
        raise ToolError("Tool execution was canceled")
    return _finished(task)


async def manage_task(runtime: Runtime, session: Session, action: str, task_id: str | None, data: str | None) -> str:
    if action == "list":
        rows = [
            f"{task.task_id} {task.status} {_clip_command(task.command)}"
            for task in session.tasks.values()
        ]
        return "No tasks" if not rows else "\n".join(rows)
    if not task_id:
        raise ToolError("TaskId is required for this action")
    task = _find_task(session, task_id)
    if action == "kill":
        runtime.kill_task(task)
        return f"Killed {task.task_id}"
    if action == "send_input":
        if data is None:
            raise ToolError("Input is required for send_input")
        if task.process.stdin is None or task.status != "RUNNING":
            raise ToolError("task is not accepting input")
        task.process.stdin.write(data.encode("utf-8"))
        await task.process.stdin.drain()
        return f"Sent input to {task.task_id}"
    if action == "status":
        if not task.done.is_set():
            try:
                await asyncio.wait_for(task.done.wait(), timeout=runtime.hold_ms / 1000)
            except TimeoutError:
                return f"{task.task_id} is still running\n{_tail(task.output)}"
        return _finished(task)
    raise ToolError(f"unknown Action {action}")


def _find_task(session: Session, task_id: str) -> Task:
    local = task_id.split("/", 1)[-1]
    for key, task in session.tasks.items():
        if key == task_id or key.endswith("/" + local) or task.task_id == task_id:
            return task
    raise ToolError(f"task {task_id} was not found in this session")


async def _pump(task: Task, session: Session) -> None:
    assert task.process.stdout is not None
    try:
        while True:
            chunk = await task.process.stdout.read(16384)
            if not chunk:
                break
            task.output.extend(chunk)
            if len(task.output) > 1_000_000:
                del task.output[:-1_000_000]
    finally:
        code = await task.process.wait()
        if task.status != "CANCELED":
            task.status = "DONE"
            task.exit_code = code
        if task.backgrounded:
            if task.status == "CANCELED":
                session.notices.append((task.task_id, f"Task {task.task_id} was canceled."))
            else:
                session.notices.append((task.task_id, f"Task {task.task_id} finished with code {code}."))
        task.done.set()


def _finished(task: Task) -> str:
    text = task.output.decode("utf-8", errors="replace")
    body = text if len(text.encode("utf-8")) <= MAX_RETURN_BYTES else _head_tail(text)
    if task.status == "CANCELED":
        return f"Command was canceled.\n\n{body or 'No output from the command.'}"
    code = task.exit_code if task.exit_code is not None else 0
    return f"Command exited with code {code}.\n\n{body or 'No output from the command.'}"


def _tail(raw: bytearray) -> str:
    text = bytes(raw).decode("utf-8", errors="replace")
    if len(text) <= 1000:
        return text
    return text[-1000:]


def _head_tail(text: str) -> str:
    encoded = text.encode("utf-8")
    head = encoded[:4000].decode("utf-8", errors="ignore")
    tail = encoded[-4000:].decode("utf-8", errors="ignore")
    return f"{head}\n<truncated>\n{tail}"


def _check_command_approval(runtime: Runtime, session: Session, command: str, confirm: bool) -> None:
    if not runtime.require_web_approval:
        if runtime.sandbox_active():
            return
        refuse_destructive(command, confirm, workspace=runtime.workspace)
        return
    reason = destructive_reason(command, workspace=runtime.workspace)
    if not reason:
        return
    if confirm and runtime.consume_approval(session.session_id, command):
        return
    approval = runtime.request_approval(session.session_id, command, reason)
    where = runtime.approval_url or "/web"
    raise ToolError(
        f"Refused a destructive command ({reason}). The owner must approve request {approval.approval_id} "
        f"on the audit page ({where}), then retry the same command with Confirm set to true. Command: {command}"
    )


def _workspace(runtime: Runtime) -> Path:
    path = runtime.workspace
    if path.exists() and not path.is_dir():
        raise ToolError(f"Workspace is not a directory: {path}")
    path.mkdir(parents=True, exist_ok=True)
    return path


def _env(workspace: Path, sandbox_home: str = "") -> dict[str, str]:
    overrides = {
        "PWD": str(workspace),
        "TERM": "dumb",
        "PAGER": "cat",
        "GIT_PAGER": "cat",
        "COLUMNS": "80",
        "LINES": "24",
    }
    if sandbox_home:
        overrides.update(sandbox_env_overrides(str(Path.home()), sandbox_home, os.environ))
    current_path = os.environ.get("PATH", "")
    env = {key: value for key, value in os.environ.items() if key != "PATH" and key not in overrides}
    merged = merge_env_path(current_path)
    if merged:
        env["PATH"] = merged
    env.update(overrides)
    return env


def _clip_command(command: str) -> str:
    collapsed = " ".join(command.split())
    if len(collapsed) <= 200:
        return collapsed
    return collapsed[:200] + "…"

