"""Isolated subprocess worker for Code Mode (``execute``) snippets.

Runs standalone with only the Python standard library so startup stays fast
(~25ms) and the worker has zero access to the MCP server's memory, sessions,
or OAuth secrets.
"""

from __future__ import annotations

import ast
import asyncio
import json
import re
import sys
import textwrap
import threading
from types import MappingProxyType
from typing import Any

TOOL_NAMES = (
    "read_file",
    "write_file",
    "edit_file",
    "run_command",
    "manage_task",
    "list_dir",
    "grep_search",
    "find_by_name",
)

SAFE_BUILTINS: MappingProxyType[str, Any] = MappingProxyType(
    {
        "abs": abs,
        "all": all,
        "any": any,
        "bool": bool,
        "chr": chr,
        "dict": dict,
        "divmod": divmod,
        "enumerate": enumerate,
        "filter": filter,
        "float": float,
        "frozenset": frozenset,
        "int": int,
        "isinstance": isinstance,
        "len": len,
        "list": list,
        "map": map,
        "max": max,
        "min": min,
        "ord": ord,
        "pow": pow,
        "range": range,
        "repr": repr,
        "reversed": reversed,
        "round": round,
        "set": set,
        "slice": slice,
        "sorted": sorted,
        "str": str,
        "sum": sum,
        "tuple": tuple,
        "zip": zip,
        "True": True,
        "False": False,
        "None": None,
        "Exception": Exception,
        "ValueError": ValueError,
        "TypeError": TypeError,
        "KeyError": KeyError,
        "IndexError": IndexError,
        "RuntimeError": RuntimeError,
        "AssertionError": AssertionError,
        "ZeroDivisionError": ZeroDivisionError,
        "StopIteration": StopIteration,
    }
)


class _SafeModule:
    __slots__ = ("_members",)

    def __init__(self, members: dict[str, Any]) -> None:
        object.__setattr__(self, "_members", MappingProxyType(members))

    def __getattr__(self, name: str) -> Any:
        members = object.__getattribute__(self, "_members")
        if name in members:
            return members[name]
        raise AttributeError(name)


SAFE_JSON = _SafeModule({"loads": json.loads, "dumps": json.dumps})
SAFE_RE = _SafeModule(
    {
        "compile": re.compile,
        "escape": re.escape,
        "findall": re.findall,
        "fullmatch": re.fullmatch,
        "match": re.match,
        "search": re.search,
        "split": re.split,
        "sub": re.sub,
        "IGNORECASE": re.IGNORECASE,
        "MULTILINE": re.MULTILINE,
        "DOTALL": re.DOTALL,
    }
)


def validate_code_ast(code: str) -> ast.Module:
    source = "async def __user():\n" + textwrap.indent(code, "    ")
    tree = ast.parse(source, filename="<execute>", mode="exec")
    if len(tree.body) != 1 or not isinstance(tree.body[0], ast.AsyncFunctionDef):
        raise ValueError("execute body must be valid Python statements")
    for node in ast.walk(tree.body[0]):
        if isinstance(node, (ast.Import, ast.ImportFrom)):
            raise ValueError("imports are not allowed in execute; use tools.*, json, or re instead")
        if isinstance(node, ast.Attribute) and node.attr.startswith("_"):
            raise ValueError(f"access to private attribute {node.attr!r} is not allowed in execute")
        if isinstance(node, ast.Name) and node.id.startswith("__"):
            raise ValueError(f"access to dunder name {node.id!r} is not allowed in execute")
        if isinstance(node, ast.FunctionDef) and node.name.startswith("__"):
            raise ValueError(f"dunder function name {node.name!r} is not allowed in execute")
        if isinstance(node, ast.AsyncFunctionDef) and node is not tree.body[0] and node.name.startswith("__"):
            raise ValueError(f"dunder function name {node.name!r} is not allowed in execute")
        if isinstance(node, ast.ClassDef) and node.name.startswith("__"):
            raise ValueError(f"dunder class name {node.name!r} is not allowed in execute")
    return tree


class _ToolsFacade:
    __slots__ = TOOL_NAMES

    def __init__(self, invoker: Any) -> None:
        for tool_name in TOOL_NAMES:
            async def _call(args: dict[str, Any], _name: str = tool_name) -> dict[str, Any]:
                return await invoker(_name, args)

            setattr(self, tool_name, _call)


_send_lock = threading.Lock()


def _send(payload: dict[str, Any]) -> None:
    try:
        line = json.dumps(payload, ensure_ascii=False, default=str) + "\n"
    except (TypeError, ValueError):
        return
    encoded = line.encode("utf-8")
    with _send_lock:
        sys.stdout.buffer.write(encoded)
        sys.stdout.buffer.flush()


async def _main() -> None:
    raw = sys.stdin.buffer.readline()
    if not raw:
        return
    init = json.loads(raw.decode("utf-8"))
    code = str(init.get("code", ""))
    tool_timeout = 65.0
    raw_timeout = init.get("tool_timeout_ms")
    if isinstance(raw_timeout, (int, float)) and not isinstance(raw_timeout, bool) and raw_timeout > 0:
        tool_timeout = float(raw_timeout) / 1000.0

    loop = asyncio.get_running_loop()
    pending: dict[int, asyncio.Future[dict[str, Any]]] = {}
    counter = 0

    def reader() -> None:
        for line in sys.stdin.buffer:
            try:
                msg = json.loads(line.decode("utf-8"))
            except (UnicodeDecodeError, json.JSONDecodeError):
                continue
            req_id = msg.get("id")
            future = pending.pop(req_id, None)
            if future is not None and not future.done():
                loop.call_soon_threadsafe(future.set_result, msg)
        for future in list(pending.values()):
            if not future.done():
                loop.call_soon_threadsafe(future.set_exception, RuntimeError("parent connection closed"))

    threading.Thread(target=reader, daemon=True).start()

    async def invoke(name: str, args: dict[str, Any]) -> dict[str, Any]:
        nonlocal counter
        counter += 1
        req_id = counter
        future: asyncio.Future[dict[str, Any]] = loop.create_future()
        pending[req_id] = future
        _send({"type": "call", "id": req_id, "name": name, "args": args})
        try:
            response = await asyncio.wait_for(future, tool_timeout)
        except TimeoutError as error:
            pending.pop(req_id, None)
            raise TimeoutError("tool call timed out") from error
        if response.get("fatal"):
            raise RuntimeError(str(response.get("text", "tool call failed")))
        return {"text": str(response.get("text", "")), "isError": bool(response.get("isError", False))}

    def log(*args: object) -> None:
        _send({"type": "log", "line": " ".join(str(arg) for arg in args)})

    try:
        tree = validate_code_ast(code)
        compiled = compile(tree, "<execute>", "exec")
        namespace: dict[str, Any] = {
            "__builtins__": SAFE_BUILTINS,
            "tools": _ToolsFacade(invoke),
            "sleep": asyncio.sleep,
            "print": log,
            "json": SAFE_JSON,
            "re": SAFE_RE,
        }
        exec(compiled, namespace, namespace)  # noqa: S102
        result = await namespace["__user"]()
        _send({"type": "done", "result": result})
    except BaseException as error:  # noqa: BLE001
        _send({"type": "error", "error": str(error) or type(error).__name__})


if __name__ == "__main__":
    asyncio.run(_main())
