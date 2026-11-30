from __future__ import annotations

import asyncio
import textwrap
import uuid
from dataclasses import dataclass, field
from typing import Any, Awaitable, Callable

from mcp.server.mcpserver.exceptions import ToolError

from gemini_hands.runtime import Runtime, Session

MAX_CALLS = 64
MAX_RUNNING = 6
MAX_DONE_EXECUTIONS = 32
MAX_LOGS = 200
MAX_LOG_CHARS = 2000

_TOOL_NAMES = (
    "read_file",
    "write_file",
    "edit_file",
    "run_command",
    "manage_task",
    "list_dir",
    "grep_search",
    "find_by_name",
)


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
    """Tool facade exposed as ``tools`` inside ``execute`` snippets.

    Does not keep direct references to ``Runtime`` or ``Execution`` as
    instance attributes so user code cannot accidentally or casually mutate
    server internals.
    """

    __slots__ = _TOOL_NAMES

    def __init__(self, invoker: Callable[[str, dict[str, Any]], Awaitable[dict[str, Any]]]) -> None:
        for tool_name in _TOOL_NAMES:
            async def _call(args: dict[str, Any], _name: str = tool_name) -> dict[str, Any]:
                return await invoker(_name, args)

            setattr(self, tool_name, _call)


async def start_execution(runtime: Runtime, session: Session, code: str, yield_ms: int) -> dict[str, Any]:
    _prune_finished(runtime)
    running = [item for item in runtime.executions.values() if getattr(item, "status", "") == "running"]
    if len(running) >= MAX_RUNNING:
        raise ToolError(f"Already running {MAX_RUNNING} scripts. Poll or cancel one first.")
    execution = Execution(execution_id=uuid.uuid4().hex, session_id=session.session_id)
    runtime.executions[execution.execution_id] = execution
    execution.task = asyncio.create_task(_run(runtime, session, execution, code))
    return await _wait(execution, yield_ms)


async def poll_execution(
    runtime: Runtime,
    session: Session,
    execution_id: str,
    yield_ms: int,
) -> dict[str, Any]:
    execution = _find_execution(runtime, session, execution_id)
    return await _wait(execution, yield_ms)


async def cancel_execution(runtime: Runtime, session: Session, execution_id: str) -> dict[str, Any]:
    execution = _find_execution(runtime, session, execution_id)
    if execution.status == "running":
        if execution.task and not execution.task.done():
            execution.task.cancel()
        execution.status = "cancelled"
        execution.done.set()
    return _snapshot(execution)


def _find_execution(runtime: Runtime, session: Session, execution_id: str) -> Execution:
    execution = runtime.executions.get(execution_id)
    if not isinstance(execution, Execution) or execution.session_id != session.session_id:
        raise ToolError(f"unknown execution {execution_id}")
    return execution


def _prune_finished(runtime: Runtime) -> None:
    finished = [
        key
        for key, item in runtime.executions.items()
        if isinstance(item, Execution) and item.status != "running" and item.done.is_set()
    ]
    for key in finished[: max(0, len(finished) - MAX_DONE_EXECUTIONS)]:
        del runtime.executions[key]


async def _run(runtime: Runtime, session: Session, execution: Execution, code: str) -> None:
    async def invoke(name: str, args: dict[str, Any]) -> dict[str, Any]:
        return await _invoke(runtime, session, execution, name, args)

    tools = CodeTools(invoke)
    source = "async def __user():\n" + textwrap.indent(code, "    ")
    namespace: dict[str, Any] = {}
    logs = execution.logs

    def log(*args: object) -> None:
        if len(logs) >= MAX_LOGS:
            return
        line = " ".join(str(arg) for arg in args)
        if len(line) > MAX_LOG_CHARS:
            line = line[:MAX_LOG_CHARS] + "…"
        logs.append(line)

    try:
        namespace.update({"tools": tools, "sleep": asyncio.sleep, "print": log})
        exec(source, namespace, namespace)  # noqa: S102
        execution.result = await namespace["__user"]()
        if execution.status == "running":
            execution.status = "completed"
    except asyncio.CancelledError:
        execution.status = "cancelled"
        raise
    except BaseException as error:  # noqa: BLE001
        execution.status = "failed"
        execution.error = str(error) or type(error).__name__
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


async def _invoke(
    runtime: Runtime,
    session: Session,
    execution: Execution,
    name: str,
    args: dict[str, Any],
) -> dict[str, Any]:
    from gemini_hands.tools import dispatch

    execution.calls += 1
    if execution.calls > MAX_CALLS:
        raise ToolError(f"script exceeded {MAX_CALLS} tool calls")
    try:
        text = await dispatch(runtime, session, name, args)
    except ToolError as error:
        return {"text": str(error), "isError": True}
    return {"text": text, "isError": False}
