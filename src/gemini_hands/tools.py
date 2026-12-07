from __future__ import annotations

import asyncio
import base64
from pathlib import Path
from typing import Annotated, Any, Literal

from mcp.server.mcpserver.context import Context
from mcp.server.mcpserver.exceptions import ToolError
from mcp.server.mcpserver.server import MCPServer
from mcp.types import ImageContent, TextContent, ToolAnnotations
from pydantic import Field

from gemini_hands import code_mode, commands, files, search
from gemini_hands.runtime import Runtime, Session
from gemini_hands.schema_clean import clean_gemini_schema
from gemini_hands.skills import render_instructions

MAX_TOOL_OUTPUT_BYTES = 64 * 1024
_OUTPUT_SUFFIX = "\n\n<output truncated at 64 KB to protect context; narrow your query or paginate>"

_BASE_GUIDE = """\
These tools run on the owner's computer. Pass absolute paths inside the configured workspace directory; file and search tools are confined to that workspace and deny sensitive credential paths. run_command starts in the configured workspace.

Prefer list_dir, grep_search, and find_by_name for looking around. Use run_command for tests, builds, and git.

read_file returns 1-based line numbers for text files and inline image content for PNG/JPEG/GIF/WebP images up to 5 MB. edit_file requires Target to match exactly once unless ReplaceAll is true.

Non-daemon commands wait on the server before returning. If a command comes back with a task id, call manage_task with Action "status" and that TaskId; the server waits again until it finishes or the hold expires.

When a change touches many files, call execute with an async Python body. Each await tools.* call returns {"text": str, "isError": bool}. Example: res = await tools.read_file({"Path": "/abs/path"}); return res["text"]. The same shape works for write_file, edit_file, run_command, manage_task, list_dir, grep_search, and find_by_name.

A path written by one Gemini session is claimed. Another session cannot write that path or its children.

"""

_GUIDE_TAIL = {
    "seatbelt": (
        "Commands run inside a macOS Seatbelt sandbox with an isolated writable HOME "
        "(harmless configs projected): files inside the workspace are authorized for "
        "read/write, writes outside workspace/HOME/temp and access to sensitive credentials "
        "(including SSH private keys) or personal home folders are blocked by the OS "
        "(pass --sandbox-ro for extra read-only host paths).\n"
    ),
    "bwrap": (
        "Commands run inside a Linux bubblewrap (bwrap) sandbox with isolated writable HOME "
        "and virtual /tmp: files inside the workspace are authorized for read/write, while "
        "writes outside and access to sensitive credentials (including SSH private keys) or "
        "personal home folders are blocked by the OS (pass --sandbox-ro for extra read-only host paths).\n"
    ),
    "none": (
        "Destructive commands are refused until the owner approves (on the audit page in remote mode, "
        "or in chat locally) and the same call is retried with Confirm true.\n"
    ),
}


def guide_text(sandbox_mode: str) -> str:
    """Static tool guide, including the sentence that matches the active sandbox."""
    return _BASE_GUIDE + _GUIDE_TAIL.get(sandbox_mode, _GUIDE_TAIL["none"])


INSTRUCTIONS = guide_text("none")


def instructions(workspace: Path, runtime: Runtime | None = None) -> str:
    """Return initialize instructions for this workspace.

    The text keeps the static tool guide, then ``Workspace root:`` from
    ``Runtime.workspace_root()``. ``AGENTS.md`` and ``CLAUDE.md`` follow when
    they exist. Skills under ``.agents/skills/*/SKILL.md`` come last, trimmed
    to the instruction budget. Pass the live ``runtime`` so ``list_skills``
    reuses the same cached index.

    The absolute workspace path is included for local, stdio, and public-tunnel
    modes (Tailscale, Cloudflare, and ``public``). Remote ``initialize`` runs
    only after the owner password approves OAuth, and ``server_info`` already
    returns this path to that client. The model needs the path to pass absolute
    paths on the first turn. ``/healthz`` still omits ``workspace`` when
    ``connect`` is not local, so an unauthenticated request does not receive it.
    """
    if runtime is None:
        runtime = Runtime(1, workspace)
    return render_instructions(guide_text(runtime.sandbox_mode()), workspace, runtime.capability_index())


def mount_tools(server: MCPServer, runtime: Runtime) -> None:
    @server.tool(
        name="read_file",
        description="Read a text file (with line numbers, up to 800 lines or 46080 bytes) or an image file (PNG/JPEG/GIF/WebP up to 5 MB) inside the workspace.",
        annotations=_read_only("Read File"),
    )
    async def read_file(
        Path: Annotated[str, Field(description="Absolute path of the file inside the workspace.")],
        ctx: Context,
        StartLine: Annotated[int | None, Field(description="First line to read, starting at 1.")] = None,
        EndLine: Annotated[int | None, Field(description="Last line to read, inclusive.")] = None,
        ByteOffset: Annotated[int | None, Field(description="Byte offset into the selected text.")] = None,
    ) -> str | list[TextContent | ImageContent]:
        args = {"Path": Path, "StartLine": StartLine, "EndLine": EndLine, "ByteOffset": ByteOffset}
        if StartLine is None and EndLine is None and ByteOffset is None:
            session = runtime.session(_session_id(ctx), _client_owner(ctx))
            try:
                image = await asyncio.to_thread(_read_allowed_image, runtime, Path)
            except OSError as error:
                err = ToolError(_os_message("read_file", error))
                runtime.record(session.session_id, "read_file", args, str(err), True)
                raise err from error
            except ToolError as error:
                runtime.record(session.session_id, "read_file", args, str(error), True)
                raise
            if image is not None:
                mime, data = image
                summary = cap_tool_output(f"Image {Path} ({mime}, {len(data)} bytes)")
                notices = runtime.take_notices(session).strip()
                recorded = summary
                blocks: list[TextContent | ImageContent] = [
                    TextContent(type="text", text=summary),
                    ImageContent(type="image", data=base64.b64encode(data).decode("ascii"), mime_type=mime),
                ]
                if notices:
                    notices = cap_tool_output(notices)
                    recorded = summary + "\n\n" + notices
                    blocks.append(TextContent(type="text", text=notices))
                runtime.record(session.session_id, "read_file", args, recorded, False)
                return blocks
        return await _call(runtime, ctx, "read_file", args)

    @server.tool(
        name="write_file",
        description="Create or replace a regular file inside the workspace. Parent directories are created. Set Overwrite or Append when the file exists.",
        annotations=_write("Write File", idempotent=False, open_world=False),
    )
    async def write_file(
        Path: Annotated[str, Field(description="Absolute path of the file inside the workspace.")],
        Content: Annotated[str, Field(description="Full contents to write.")],
        ctx: Context,
        Overwrite: Annotated[bool, Field(description="Replace an existing file.")] = False,
        Append: Annotated[bool, Field(description="Append to an existing file (prepends a newline if the file does not end with one).")] = False,
        ArtifactMetadata: Annotated[dict[str, Any] | None, Field(description="Ignored. Omit for ordinary files.")] = None,
    ) -> str:
        del ArtifactMetadata
        return await _call(runtime, ctx, "write_file", {
            "Path": Path, "Content": Content, "Overwrite": Overwrite, "Append": Append,
        })

    @server.tool(
        name="edit_file",
        description="Replace exact Target text in a file inside the workspace. Target must match exactly once unless ReplaceAll is true.",
        annotations=_write("Edit File", idempotent=False, open_world=False),
    )
    async def edit_file(
        Path: Annotated[str, Field(description="Absolute path of the file inside the workspace.")],
        Target: Annotated[str, Field(description="Exact text to replace.")],
        Replacement: Annotated[str, Field(description="Text to put in place of Target. Empty deletes it.")],
        ctx: Context,
        ReplaceAll: Annotated[bool, Field(description="Replace every occurrence instead of requiring a unique match.")] = False,
        ArtifactMetadata: Annotated[dict[str, Any] | None, Field(description="Ignored. Omit for ordinary files.")] = None,
    ) -> str:
        del ArtifactMetadata
        return await _call(runtime, ctx, "edit_file", {
            "Path": Path, "Target": Target, "Replacement": Replacement, "ReplaceAll": ReplaceAll,
        })

    @server.tool(
        name="list_dir",
        description="List one directory inside the workspace. Prefer this over a shell ls.",
        annotations=_read_only("List Directory"),
    )
    async def list_dir(
        Path: Annotated[str, Field(description="Absolute directory path inside the workspace.")],
        ctx: Context,
    ) -> str:
        return await _call(runtime, ctx, "list_dir", {"Path": Path})

    @server.tool(
        name="grep_search",
        description="Search file contents under a workspace path. Prefer this over a shell grep.",
        annotations=_read_only("Search File Contents"),
    )
    async def grep_search(
        Path: Annotated[str, Field(description="Absolute file or directory inside the workspace.")],
        Query: Annotated[str, Field(description="Text to find. A regular expression when IsRegex is true.")],
        ctx: Context,
        CaseInsensitive: Annotated[bool, Field(description="Ignore case.")] = False,
        IsRegex: Annotated[bool, Field(description="Treat Query as a regular expression.")] = False,
    ) -> str:
        return await _call(runtime, ctx, "grep_search", {
            "Path": Path, "Query": Query, "CaseInsensitive": CaseInsensitive, "IsRegex": IsRegex,
        })

    @server.tool(
        name="find_by_name",
        description="Find files or directories by name glob inside the workspace. Prefer this over find or ls.",
        annotations=_read_only("Find Files by Name"),
    )
    async def find_by_name(
        Path: Annotated[str, Field(description="Absolute directory to search inside the workspace.")],
        Pattern: Annotated[str, Field(description="Glob matched against each name, such as *.py.")],
        ctx: Context,
    ) -> str:
        return await _call(runtime, ctx, "find_by_name", {"Path": Path, "Pattern": Pattern})

    @server.tool(
        name="run_command",
        description="Run a shell command in the workspace. The server waits for it to finish. A long command returns a task id for manage_task.",
        annotations=_write("Run Shell Command", idempotent=False, open_world=True),
    )
    async def run_command(
        CommandLine: Annotated[str, Field(description="Exact command line.")],
        toolSummary: Annotated[str, Field(description="Short noun phrase describing the command.")],
        WaitMsBeforeAsync: Annotated[int, Field(description="Hint from 500 to 10000. The server may wait longer.")],
        ctx: Context,
        IsDaemon: Annotated[bool, Field(description="True for a process that should stay running, such as a dev server.")] = False,
        Confirm: Annotated[bool, Field(description="Optional confirmation flag used only when OS sandboxing is inactive and a command was refused.")] = False,
    ) -> str:
        return await _call(runtime, ctx, "run_command", {
            "CommandLine": CommandLine,
            "toolSummary": toolSummary,
            "WaitMsBeforeAsync": WaitMsBeforeAsync,
            "IsDaemon": IsDaemon,
            "Confirm": Confirm,
        })

    @server.tool(
        name="manage_task",
        description="List, wait on, write to, or kill a background command from this session.",
        annotations=_write("Manage Background Task", idempotent=False, open_world=False),
    )
    async def manage_task(
        Action: Annotated[
            Literal["list", "status", "send_input", "kill"],
            Field(description="Operation to perform on background tasks."),
        ],
        ctx: Context,
        TaskId: Annotated[str | None, Field(description="Task id returned by run_command.")] = None,
        Input: Annotated[str | None, Field(description="Bytes to write to the task. Required for send_input.")] = None,
    ) -> str:
        return await _call(runtime, ctx, "manage_task", {"Action": Action, "TaskId": TaskId, "Input": Input})

    @server.tool(
        name="execute",
        description="Run an isolated async Python snippet that can await tools.* to batch many local operations in one call.",
        annotations=_write("Execute Code Mode Script", idempotent=False, open_world=True),
    )
    async def execute(
        code: Annotated[str, Field(description="Async Python body. Each await tools.* call returns {'text': str, 'isError': bool}; e.g. res = await tools.read_file({'Path': '/abs'}); return res['text'].")],
        ctx: Context,
        yield_time_ms: Annotated[int | None, Field(description="How long to wait before returning an execution_id.")] = None,
    ) -> str:
        return await _call(runtime, ctx, "execute", {"code": code, "yield_time_ms": yield_time_ms})

    @server.tool(
        name="poll_execution",
        description="Wait for an execute snippet that was still running.",
        annotations=_read_only("Poll Code Mode Execution"),
    )
    async def poll_execution(
        execution_id: Annotated[str, Field(description="execution_id from execute.")],
        ctx: Context,
        yield_time_ms: Annotated[int | None, Field(description="How long to wait.")] = None,
    ) -> str:
        return await _call(runtime, ctx, "poll_execution", {
            "execution_id": execution_id, "yield_time_ms": yield_time_ms,
        })

    @server.tool(
        name="cancel_execution",
        description="Cancel a running execute snippet.",
        annotations=_write("Cancel Code Mode Execution", idempotent=True, open_world=False),
    )
    async def cancel_execution(
        execution_id: Annotated[str, Field(description="execution_id from execute.")],
        ctx: Context,
    ) -> str:
        return await _call(runtime, ctx, "cancel_execution", {"execution_id": execution_id})

    @server.tool(
        name="list_skills",
        description="Return the workspace skill and convention index as JSON (name, description, and absolute path). Does not include file bodies.",
        annotations=_read_only("List Workspace Skills"),
    )
    async def list_skills(ctx: Context) -> str | list[TextContent]:
        session = runtime.session(_session_id(ctx), _client_owner(ctx))
        try:
            text = runtime.capability_index().to_json()
        except OSError as error:
            err = ToolError(_os_message("list_skills", error))
            runtime.record(session.session_id, "list_skills", {}, str(err), True)
            raise err from error
        return finish_tool(runtime, session, "list_skills", {}, text)

    for tool in server._tool_manager.list_tools():
        tool.parameters = clean_gemini_schema(tool.parameters)


def _read_allowed_image(runtime: Runtime, raw_path: str) -> tuple[str, bytes] | None:
    path = files.absolute_path(str(raw_path))
    runtime.ensure_allowed_path(path)
    return files.read_image(path)


async def dispatch(runtime: Runtime, session: Session, name: str, args: dict[str, Any]) -> str:
    try:
        return await _dispatch(runtime, session, name, args)
    except OSError as error:
        raise ToolError(_os_message(name, error)) from error


async def _dispatch(runtime: Runtime, session: Session, name: str, args: dict[str, Any]) -> str:
    if name == "read_file":
        path = files.absolute_path(str(args.get("Path", "")))
        start_line = _optional_int(args.get("StartLine"), "StartLine")
        end_line = _optional_int(args.get("EndLine"), "EndLine")
        byte_offset = _optional_int(args.get("ByteOffset"), "ByteOffset")
        return await asyncio.to_thread(_read_checked, runtime, path, start_line, end_line, byte_offset)
    if name in {"write_file", "edit_file"}:
        path = files.absolute_path(str(args.get("Path", "")))
        return await asyncio.to_thread(_write_or_edit, runtime, session, name, path, args)
    if name == "list_dir":
        path = files.absolute_path(str(args.get("Path", "")))
        return await asyncio.to_thread(_list_checked, runtime, path)
    if name == "grep_search":
        path = files.absolute_path(str(args.get("Path", "")))
        return await asyncio.to_thread(
            _grep_checked,
            runtime,
            path,
            str(args.get("Query", "")),
            _bool_arg(args, "CaseInsensitive"),
            _bool_arg(args, "IsRegex"),
        )
    if name == "find_by_name":
        path = files.absolute_path(str(args.get("Path", "")))
        return await asyncio.to_thread(_find_checked, runtime, path, str(args.get("Pattern", "")))
    if name == "run_command":
        raw_wait = args.get("WaitMsBeforeAsync")
        wait_ms = 5000 if raw_wait is None else _required_int(raw_wait, "WaitMsBeforeAsync")
        return await commands.run_command(
            runtime,
            session,
            str(args.get("CommandLine", "")),
            _bool_arg(args, "IsDaemon"),
            wait_ms,
            _bool_arg(args, "Confirm"),
        )
    if name == "manage_task":
        task_id = args.get("TaskId")
        data = args.get("Input")
        return await commands.manage_task(
            runtime,
            session,
            str(args.get("Action", "")),
            str(task_id) if task_id else None,
            str(data) if data is not None else None,
        )
    if name == "execute":
        code = str(args.get("code", ""))
        if not code.strip():
            raise ToolError("execute requires code")
        snapshot = await code_mode.start_execution(runtime, session, code, _yield_ms(runtime, args.get("yield_time_ms")))
        return _snapshot_text(snapshot)
    if name == "poll_execution":
        snapshot = await code_mode.poll_execution(
            runtime, session, str(args.get("execution_id", "")), _yield_ms(runtime, args.get("yield_time_ms")),
        )
        return _snapshot_text(snapshot)
    if name == "cancel_execution":
        snapshot = await code_mode.cancel_execution(runtime, session, str(args.get("execution_id", "")))
        return _snapshot_text(snapshot)
    raise ToolError(f"unknown tool {name}")


def _read_checked(
    runtime: Runtime,
    path: Any,
    start_line: int | None,
    end_line: int | None,
    byte_offset: int | None,
) -> str:
    runtime.ensure_allowed_path(path)
    return files.read_file(path, start_line, end_line, byte_offset)


def _list_checked(runtime: Runtime, path: Any) -> str:
    runtime.ensure_allowed_path(path)
    return search.list_dir(path, is_allowed=runtime.is_path_allowed)


def _grep_checked(runtime: Runtime, path: Any, query: str, case_insensitive: bool, is_regex: bool) -> str:
    runtime.ensure_allowed_path(path)
    return search.grep_search(path, query, case_insensitive, is_regex, is_allowed=runtime.is_path_allowed)


def _find_checked(runtime: Runtime, path: Any, pattern: str) -> str:
    runtime.ensure_allowed_path(path)
    return search.find_by_name(path, pattern, is_allowed=runtime.is_path_allowed)


def _write_or_edit(runtime: Runtime, session: Session, name: str, path: Any, args: dict[str, Any]) -> str:
    runtime.ensure_allowed_path(path)
    with runtime.lock(path):
        runtime.ensure_claim(session, path)
        if name == "write_file":
            content = args.get("Content")
            return files.write_file(
                path,
                "" if content is None else str(content),
                _bool_arg(args, "Overwrite"),
                _bool_arg(args, "Append"),
            )
        return files.edit_file(
            path,
            str(args.get("Target", "")),
            str(args.get("Replacement", "")),
            replace_all=_bool_arg(args, "ReplaceAll"),
        )


async def _call(runtime: Runtime, ctx: Context, name: str, args: dict[str, Any]) -> str | list[TextContent]:
    session = runtime.session(_session_id(ctx), _client_owner(ctx))
    try:
        text = await dispatch(runtime, session, name, args)
    except ToolError as error:
        runtime.record(session.session_id, name, args, str(error), True)
        raise
    skip = args.get("TaskId") if name == "manage_task" else None
    return finish_tool(runtime, session, name, args, text, skip)


def finish_tool(
    runtime: Runtime,
    session: Session,
    name: str,
    args: object,
    text: str,
    skip: object = None,
) -> str | list[TextContent]:
    """Cap one tool result and return background notices as a second text block."""
    capped = cap_tool_output(text)
    notices = runtime.take_notices(session, str(skip) if skip else None).strip()
    recorded = capped
    if notices:
        notices = cap_tool_output(notices)
        recorded = capped + "\n\n" + notices
        runtime.record(session.session_id, name, args, recorded, False)
        return [
            TextContent(type="text", text=capped),
            TextContent(type="text", text=notices),
        ]
    runtime.record(session.session_id, name, args, recorded, False)
    return capped


def cap_tool_output(text: str) -> str:
    """Keep a tool result within 64 KB of UTF-8, matching the Go server."""
    raw = text.encode("utf-8")
    if len(raw) <= MAX_TOOL_OUTPUT_BYTES:
        return text
    suffix = _OUTPUT_SUFFIX.encode("utf-8")
    limit = MAX_TOOL_OUTPUT_BYTES - len(suffix)
    if limit < 0:
        limit = 0
    return _trim_utf8_text(text, limit) + _OUTPUT_SUFFIX


def _trim_utf8_text(text: str, max_bytes: int) -> str:
    if max_bytes <= 0:
        return ""
    raw = text.encode("utf-8")
    if len(raw) <= max_bytes:
        return text
    end = max_bytes
    while end > 0 and (raw[end] & 0xC0) == 0x80:
        end -= 1
    return raw[:end].decode("utf-8", errors="ignore")


def _read_only(title: str) -> ToolAnnotations:
    return ToolAnnotations(
        title=title,
        read_only_hint=True,
        destructive_hint=False,
        idempotent_hint=True,
        open_world_hint=False,
    )


def _write(title: str, *, idempotent: bool, open_world: bool) -> ToolAnnotations:
    return ToolAnnotations(
        title=title,
        read_only_hint=False,
        destructive_hint=True,
        idempotent_hint=idempotent,
        open_world_hint=open_world,
    )


def _os_message(name: str, error: OSError) -> str:
    detail = error.strerror or str(error)
    target = error.filename
    if isinstance(target, bytes):
        target = target.decode(errors="replace")
    suffix = f" ({target})" if target else ""
    hint = ""
    if getattr(error, "errno", None) in {1, 13, 30}:  # EPERM, EACCES, EROFS
        hint = ". The path is not writable by this process"
    return f"{name} failed: {detail}{suffix}{hint}"


def _session_id(ctx: Context) -> str:
    try:
        request_context = ctx.request_context
    except (LookupError, ValueError):
        return "stateless"
    request = request_context.request if request_context else None
    if request is None:
        return "stateless"
    raw = request.headers.get("mcp-session-id", "").strip()
    return raw or "stateless"


def _client_owner(ctx: Context) -> str | None:
    """Name the OAuth client that sent the request, or None without OAuth (local)."""
    try:
        request_context = ctx.request_context
    except (LookupError, ValueError):
        return None
    request = request_context.request if request_context else None
    if request is None:
        return None
    user = request.scope.get("user")
    client_id = getattr(getattr(user, "access_token", None), "client_id", None)
    return f"client:{client_id}" if client_id else None


def _bool_arg(args: dict[str, Any], name: str, default: bool = False) -> bool:
    value = args.get(name)
    if value is None:
        return default
    if isinstance(value, bool):
        return value
    raise ToolError(f"{name} must be a boolean")


def _required_int(value: object, name: str) -> int:
    if isinstance(value, bool):
        raise ToolError(f"{name} must be an integer")
    try:
        return int(value)  # type: ignore[arg-type]
    except (TypeError, ValueError) as error:
        raise ToolError(f"{name} must be an integer") from error


def _optional_int(value: object, name: str = "value") -> int | None:
    if value is None:
        return None
    return _required_int(value, name)


def _yield_ms(runtime: Runtime, value: object) -> int:
    if value is None:
        return runtime.hold_ms
    parsed = _required_int(value, "yield_time_ms")
    return min(runtime.hold_ms, max(200, parsed))


def _snapshot_text(snapshot: dict[str, Any]) -> str:
    import json

    return json.dumps(snapshot, ensure_ascii=False, default=str)
