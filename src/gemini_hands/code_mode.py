from __future__ import annotations

import asyncio
import textwrap
import uuid
from dataclasses import dataclass, field
from typing import Any

from mcp.server.mcpserver.exceptions import ToolError

from gemini_hands.runtime import Runtime, Session

MAX_CALLS = 64
MAX_RUNNING = 6


@dataclass
class Execution:
    execution_id: str
    session_id: str
    status: str = "running"
    result: Any = None
    error: str | None = None
    logs: list[str] = field(default_factory=list)
    calls: int = 0
    done: asyncio.Event = field(default_factory=asyncio.Event)
    task: asyncio.Task[None] | None = None


class CodeTools:
    def __init__(self, runtime: Runtime, session: Session, execution: Execution) -> None:
        self._runtime = runtime
        self._session = session
        self._execution = execution

    async def read_file(self, args: dict[str, Any]) -> dict[str, Any]:
        return await _invoke(self, "read_file", args)

    async def write_file(self, args: dict[str, Any]) -> dict[str, Any]:
        return await _invoke(self, "write_file", args)

    async def edit_file(self, args: dict[str, Any]) -> dict[str, Any]:
        return await _invoke(self, "edit_file", args)

    async def run_command(self, args: dict[str, Any]) -> dict[str, Any]:
        return await _invoke(self, "run_command", args)

    async def manage_task(self, args: dict[str, Any]) -> dict[str, Any]:
        return await _invoke(self, "manage_task", args)

    async def list_dir(self, args: dict[str, Any]) -> dict[str, Any]:
        return await _invoke(self, "list_dir", args)

    async def grep_search(self, args: dict[str, Any]) -> dict[str, Any]:
        return await _invoke(self, "grep_search", args)

    async def find_by_name(self, args: dict[str, Any]) -> dict[str, Any]:
        return await _invoke(self, "find_by_name", args)


async def start_execution(runtime: Runtime, session: Session, code: str, yield_ms: int) -> dict[str, Any]:
    running = [item for item in runtime.executions.values() if getattr(item, "status", "") == "running"]
    if len(running) >= MAX_RUNNING:
        raise ToolError(f"Already running {MAX_RUNNING} scripts. Poll or cancel one first.")
    execution = Execution(execution_id=uuid.uuid4().hex, session_id=session.session_id)
    runtime.executions[execution.execution_id] = execution
    execution.task = asyncio.create_task(_run(runtime, session, execution, code))
    return await _wait(execution, yield_ms)


async def poll_execution(runtime: Runtime, execution_id: str, yield_ms: int) -> dict[str, Any]:
    execution = runtime.executions.get(execution_id)
    if not isinstance(execution, Execution):
        raise ToolError(f"unknown execution {execution_id}")
    return await _wait(execution, yield_ms)


async def cancel_execution(runtime: Runtime, execution_id: str) -> dict[str, Any]:
    execution = runtime.executions.get(execution_id)
    if not isinstance(execution, Execution):
        raise ToolError(f"unknown execution {execution_id}")
    if execution.task and not execution.task.done():
        execution.task.cancel()
    execution.status = "cancelled"
    execution.done.set()
    return _snapshot(execution)


async def _run(runtime: Runtime, session: Session, execution: Execution, code: str) -> None:
    tools = CodeTools(runtime, session, execution)
    source = "async def __user():\n" + textwrap.indent(code, "    ")
    namespace: dict[str, Any] = {}
    logs = execution.logs

    def log(*args: object) -> None:
        logs.append(" ".join(str(arg) for arg in args))

    try:
        namespace.update({"tools": tools, "sleep": asyncio.sleep, "print": log})
        exec(source, namespace, namespace)  # noqa: S102
        execution.result = await namespace["__user"]()
        execution.status = "completed"
    except asyncio.CancelledError:
        execution.status = "cancelled"
        raise
    except Exception as error:  # noqa: BLE001
        execution.status = "failed"
        execution.error = str(error)
    finally:
        execution.done.set()


async def _wait(execution: Execution, yield_ms: int) -> dict[str, Any]:
    try:
        await asyncio.wait_for(execution.done.wait(), timeout=max(yield_ms, 1) / 1000)
    except TimeoutError:
        pass
    return _snapshot(execution)


def _snapshot(execution: Execution) -> dict[str, Any]:
    payload: dict[str, Any] = {
        "execution_id": execution.execution_id,
        "status": execution.status,
        "running": execution.status == "running",
        "logs": execution.logs,
    }
    if execution.status == "completed":
        payload["result"] = execution.result
    if execution.error:
        payload["error"] = execution.error
    return payload


async def _invoke(owner: CodeTools, name: str, args: dict[str, Any]) -> dict[str, Any]:
    from gemini_hands.tools import dispatch

    owner._execution.calls += 1
    if owner._execution.calls > MAX_CALLS:
        raise ToolError(f"script exceeded {MAX_CALLS} tool calls")
    try:
        text = await dispatch(owner._runtime, owner._session, name, args)
    except ToolError as error:
        return {"text": str(error), "isError": True}
    return {"text": text, "isError": False}
