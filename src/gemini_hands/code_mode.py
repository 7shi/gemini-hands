from __future__ import annotations

import asyncio
import contextlib
import json
import os
import signal
import sys
import time
import uuid
from dataclasses import dataclass, field
from pathlib import Path
from typing import Any

from mcp.server.mcpserver.exceptions import ToolError

from gemini_hands._code_worker import validate_code_ast
from gemini_hands._worker_flag import WORKER_FLAG
from gemini_hands.runtime import Runtime, Session

MAX_CALLS = 64
MAX_RUNNING = 6
MAX_DONE_EXECUTIONS = 32
MAX_LOGS = 200
MAX_LOG_CHARS = 2000
MAX_LOG_TOTAL_BYTES = 8 * 1024
MAX_RESULT_BYTES = 24 * 1024
MAX_ERROR_BYTES = 4 * 1024
MAX_EXECUTION_SECONDS = 120.0
_RESULT_NOTE = (
    "Result exceeded 24 KB and was truncated. Filter or summarize inside execute, "
    "or write to a workspace file and read with read_file."
)
_STREAM_LIMIT = 10 * 1024 * 1024
_WORKER_SCRIPT = Path(__file__).with_name("_code_worker.py")


def worker_command() -> list[str]:
    """Start the isolated Code Mode worker.

    A frozen build is the program itself, not a Python interpreter, so it
    re-executes with ``WORKER_FLAG`` instead of launching ``_code_worker.py``.
    """
    if getattr(sys, "frozen", False):
        return [sys.executable, WORKER_FLAG]
    return [sys.executable, str(_WORKER_SCRIPT)]


@dataclass
class Execution:
    execution_id: str
    session_id: str
    status: str = "running"
    result: Any = None
    error: str | None = None
    logs: list[str] = field(default_factory=list)
    log_bytes: int = 0
    logs_truncated: bool = False
    calls: int = 0
    done: asyncio.Event = field(default_factory=asyncio.Event)
    task: asyncio.Task[None] | None = None
    process: asyncio.subprocess.Process | None = None


async def start_execution(runtime: Runtime, session: Session, code: str, yield_ms: int) -> dict[str, Any]:
    _prune_finished(runtime)
    running = [item for item in runtime.executions.values() if getattr(item, "status", "") == "running"]
    if len(running) >= MAX_RUNNING:
        raise ToolError(f"Already running {MAX_RUNNING} scripts. Poll or cancel one first.")
    execution = Execution(execution_id=uuid.uuid4().hex, session_id=session.session_id)
    runtime.executions[execution.execution_id] = execution

    try:
        validate_code_ast(code)
    except BaseException as error:  # noqa: BLE001
        execution.status = "failed"
        execution.error = str(error) or type(error).__name__
        execution.done.set()
        return _snapshot(execution)

    execution.task = asyncio.create_task(_run_isolated(runtime, session, execution, code))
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
        _kill_worker(execution.process)
        execution.status = "cancelled"
        if execution.task and not execution.task.done():
            execution.task.cancel()
            with contextlib.suppress(asyncio.CancelledError, TimeoutError):
                await asyncio.wait_for(asyncio.shield(execution.task), timeout=1.0)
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


async def _run_isolated(runtime: Runtime, session: Session, execution: Execution, code: str) -> None:
    worker_env = {
        "PATH": os.environ.get("PATH", ""),
        "PYTHONIOENCODING": "utf-8",
    }
    proc = await asyncio.create_subprocess_exec(
        *worker_command(),
        stdin=asyncio.subprocess.PIPE,
        stdout=asyncio.subprocess.PIPE,
        stderr=asyncio.subprocess.PIPE,
        env=worker_env,
        start_new_session=True,
        limit=_STREAM_LIMIT,
    )
    execution.process = proc
    assert proc.stdin is not None and proc.stdout is not None and proc.stderr is not None
    write_lock = asyncio.Lock()
    call_tasks: set[asyncio.Task[None]] = set()
    deadline = time.monotonic() + MAX_EXECUTION_SECONDS

    async def send_reply(payload: dict[str, Any]) -> None:
        if proc.stdin is None or proc.stdin.is_closing():
            return
        raw = (json.dumps(payload, ensure_ascii=False, default=str) + "\n").encode("utf-8")
        async with write_lock:
            try:
                proc.stdin.write(raw)
                await proc.stdin.drain()
            except (BrokenPipeError, ConnectionResetError, OSError):
                return

    async def handle_call(req_id: object, name: str, args: object) -> None:
        reply = await _invoke(runtime, session, execution, name, args)
        reply["id"] = req_id
        await send_reply(reply)

    try:
        tool_timeout_ms = 60_000
        if runtime.hold_ms + 15_000 > tool_timeout_ms:
            tool_timeout_ms = runtime.hold_ms + 15_000
        await send_reply({"type": "run", "code": code, "tool_timeout_ms": tool_timeout_ms})
        while True:
            remaining = deadline - time.monotonic()
            if remaining <= 0:
                _kill_worker(proc)
                if execution.status == "running":
                    execution.status = "failed"
                    execution.error = f"execution timed out after {MAX_EXECUTION_SECONDS:g}s"
                break
            try:
                raw_line = await asyncio.wait_for(proc.stdout.readline(), timeout=remaining)
            except TimeoutError:
                _kill_worker(proc)
                if execution.status == "running":
                    execution.status = "failed"
                    execution.error = f"execution timed out after {MAX_EXECUTION_SECONDS:g}s"
                break
            if not raw_line:
                break
            try:
                msg = json.loads(raw_line.decode("utf-8"))
            except (UnicodeDecodeError, json.JSONDecodeError):
                continue
            kind = msg.get("type")
            if kind == "log":
                _append_log(execution, str(msg.get("line", "")))
            elif kind == "call":
                task = asyncio.create_task(handle_call(msg.get("id"), str(msg.get("name", "")), msg.get("args")))
                call_tasks.add(task)
                task.add_done_callback(call_tasks.discard)
            elif kind == "done":
                execution.result = msg.get("result")
                if execution.status == "running":
                    execution.status = "completed"
                break
            elif kind == "error":
                if execution.status == "running":
                    execution.status = "failed"
                    execution.error = str(msg.get("error", "execution failed"))
                break

        if execution.status == "running":
            stderr_bytes = await proc.stderr.read(4096)
            detail = stderr_bytes.decode("utf-8", errors="replace").strip()
            execution.status = "failed"
            execution.error = detail or "execute worker exited unexpectedly"
    except asyncio.CancelledError:
        _kill_worker(proc)
        execution.status = "cancelled"
        raise
    except BaseException as error:  # noqa: BLE001
        _kill_worker(proc)
        if execution.status == "running":
            execution.status = "failed"
            execution.error = str(error) or type(error).__name__
    finally:
        for task in list(call_tasks):
            task.cancel()
        if proc.stdin and not proc.stdin.is_closing():
            proc.stdin.close()
        if proc.returncode is None:
            _kill_worker(proc)
        try:
            await asyncio.wait_for(proc.wait(), timeout=2.0)
        except TimeoutError:
            _kill_worker(proc)
        execution.done.set()


def _kill_worker(proc: asyncio.subprocess.Process | None) -> None:
    if proc is None or proc.returncode is not None or not proc.pid:
        return
    try:
        os.killpg(proc.pid, signal.SIGKILL)
    except ProcessLookupError:
        pass
    except PermissionError:
        proc.kill()


async def _wait(execution: Execution, yield_ms: int) -> dict[str, Any]:
    try:
        await asyncio.wait_for(execution.done.wait(), timeout=max(yield_ms, 1) / 1000)
    except TimeoutError:
        pass
    return _snapshot(execution)


def _append_log(execution: Execution, line: str) -> None:
    if execution.logs_truncated:
        return
    if len(execution.logs) >= MAX_LOGS:
        execution.logs_truncated = True
        return
    if len(line) > MAX_LOG_CHARS:
        line = line[:MAX_LOG_CHARS] + "…"
    encoded = line.encode("utf-8")
    if execution.log_bytes + len(encoded) > MAX_LOG_TOTAL_BYTES:
        execution.logs_truncated = True
        if not execution.logs:
            remain = MAX_LOG_TOTAL_BYTES - len("…".encode("utf-8"))
            trimmed = _trim_utf8(line, remain) + "…"
            execution.logs.append(trimmed)
            execution.log_bytes += len(trimmed.encode("utf-8"))
        return
    execution.logs.append(line)
    execution.log_bytes += len(encoded)


def _snapshot(execution: Execution) -> dict[str, Any]:
    payload: dict[str, Any] = {
        "execution_id": execution.execution_id,
        "status": execution.status,
        "running": execution.status == "running",
        "logs": list(execution.logs),
    }
    if execution.logs_truncated:
        payload["logs_truncated"] = True
    if execution.status == "completed":
        bounded, truncated = _truncate_result(execution.result, MAX_RESULT_BYTES)
        payload["result"] = bounded
        if truncated:
            payload["truncated"] = True
            payload["truncation_note"] = _RESULT_NOTE
    if execution.error:
        payload["error"] = _cap_error(execution.error)
    return payload


def _cap_error(text: str) -> str:
    raw = text.encode("utf-8")
    if len(raw) <= MAX_ERROR_BYTES:
        return text
    remain = MAX_ERROR_BYTES - len("…".encode("utf-8"))
    return _trim_utf8(text, remain) + "…"


def _truncate_result(result: Any, max_bytes: int) -> tuple[Any, bool]:
    try:
        raw = json.dumps(result, ensure_ascii=False, default=str)
    except (TypeError, ValueError):
        raw = None
    if raw is not None and len(raw.encode("utf-8")) <= max_bytes:
        return result, False
    if isinstance(result, str):
        text = result
    elif raw is not None:
        text = raw
    else:
        text = str(result)
    budget = max_bytes - 4
    if budget < 0:
        budget = 0
    while True:
        preview = _trim_utf8(text, budget) + "…"
        try:
            encoded = json.dumps(preview, ensure_ascii=False)
        except (TypeError, ValueError):
            encoded = None
        if (encoded is not None and len(encoded.encode("utf-8")) <= max_bytes) or budget == 0:
            return preview, True
        assert encoded is not None
        size = len(encoded.encode("utf-8"))
        next_budget = budget * max_bytes // size if size else 0
        if next_budget >= budget:
            next_budget = budget - 16
        if next_budget < 0:
            next_budget = 0
        budget = next_budget


def _trim_utf8(text: str, max_bytes: int) -> str:
    if max_bytes <= 0:
        return ""
    raw = text.encode("utf-8")
    if len(raw) <= max_bytes:
        return text
    end = max_bytes
    while end > 0 and (raw[end] & 0xC0) == 0x80:
        end -= 1
    return raw[:end].decode("utf-8", errors="ignore")


async def _invoke(
    runtime: Runtime,
    session: Session,
    execution: Execution,
    name: str,
    args: object,
) -> dict[str, Any]:
    from gemini_hands.tools import dispatch

    if not isinstance(args, dict):
        return {"text": f"{name} arguments must be a dict", "isError": True}
    if name == "run_command" and args.get("Confirm") is not None and args.get("Confirm") is not False:
        return {
            "text": "Confirm=true is not allowed inside execute; call run_command directly after user confirmation.",
            "isError": True,
        }

    execution.calls += 1
    if execution.calls > MAX_CALLS:
        return {"text": f"script exceeded {MAX_CALLS} tool calls", "isError": True, "fatal": True}
    try:
        text = await dispatch(runtime, session, name, args)
    except ToolError as error:
        return {"text": str(error), "isError": True}
    return {"text": text, "isError": False}
