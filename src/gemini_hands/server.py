from __future__ import annotations

import json

from mcp.server.auth.settings import AuthSettings, ClientRegistrationOptions
from mcp.server.mcpserver import MCPServer
from mcp.server.mcpserver.context import Context
from mcp.server.transport_security import TransportSecuritySettings
from mcp.types import TextContent
from pydantic import AnyHttpUrl
from starlette.applications import Starlette
from starlette.requests import Request
from starlette.responses import JSONResponse

from gemini_hands.auth import load_owner_token
from gemini_hands.branding import TITLE, mount_icons, server_icons
from gemini_hands.config import Config, Endpoint, config_dir, resolve_endpoint
from gemini_hands.oauth_provider import OwnerOAuthProvider
from gemini_hands.runtime import Runtime
from gemini_hands.token_auth import BasicClientFormMiddleware
from gemini_hands.tools import _read_only, finish_tool, instructions, mount_tools
from gemini_hands.web import WebGate, mount_approval, mount_web

SERVER_DESCRIPTION = "Local workspace file, search, command, and Code Mode MCP server."


def build_server(
    config: Config,
    endpoint: Endpoint,
    runtime: Runtime | None = None,
    *,
    audit_path: str = "",
    disable_sandbox: bool = False,
    sandbox_ro: list[str] | tuple[str, ...] = (),
) -> tuple[MCPServer, Runtime]:
    base = endpoint.public_base_url or endpoint.local_base_url
    remote = endpoint.connect != "local"
    runtime = runtime or Runtime(
        config.hold_ms,
        config.workspace,
        require_web_approval=remote,
        approval_url=f"{base}/web" if remote else None,
    )
    _apply_runtime_policy(runtime, audit_path, disable_sandbox, sandbox_ro)
    owner = load_owner_token()
    provider = None
    auth = None
    if remote:
        provider = OwnerOAuthProvider(
            owner_token=owner,
            resource_urls=set(endpoint.mcp_urls),
            approval_base_url=base,
            state_path=config_dir() / "oauth.json",
        )
        auth = AuthSettings(
            issuer_url=AnyHttpUrl(base),
            resource_server_url=AnyHttpUrl(f"{base}/mcp"),
            client_registration_options=ClientRegistrationOptions(
                enabled=True,
                valid_scopes=["gemini-hands"],
                default_scopes=["gemini-hands"],
            ),
            required_scopes=["gemini-hands"],
            validate_token_resource=False,
        )
    server = MCPServer(
        name="gemini-hands",
        title=TITLE,
        description=SERVER_DESCRIPTION,
        instructions=instructions(runtime.workspace_root(), runtime),
        icons=server_icons(endpoint.public_base_url),
        auth_server_provider=provider,
        auth=auth,
    )
    mount_tools(server, runtime)
    mount_icons(server)
    mount_web(server, WebGate(owner, runtime), secure=endpoint.connect != "local")
    if provider is not None:
        mount_approval(server, provider)

    @server.custom_route("/healthz", methods=["GET"])
    async def healthz(_request: Request) -> JSONResponse:
        payload: dict[str, object] = {
            "ok": True,
            "connect": endpoint.connect,
            "tools": True,
        }
        if endpoint.connect == "local":
            payload["listen"] = f"{endpoint.listen_host}:{endpoint.listen_port}"
            payload["mcp"] = list(endpoint.mcp_urls)
            payload["workspace"] = config.workspace
        return JSONResponse(payload)

    @server.tool(
        name="server_info",
        description="Report how this machine is reachable. Does not read files or run commands.",
        annotations=_read_only("Server Info"),
    )
    def server_info(ctx: Context) -> str | list[TextContent]:
        session = runtime.session(_session_id(ctx))
        text = json.dumps(
            {
                "connect": endpoint.connect,
                "localMcp": f"{endpoint.local_base_url}/mcp",
                "publicMcp": f"{endpoint.public_base_url}/mcp" if endpoint.public_base_url else None,
                "workspace": config.workspace,
                "sandbox": runtime.sandbox_mode(),
            },
            ensure_ascii=False,
        )
        return finish_tool(runtime, session, "server_info", {}, text)

    from gemini_hands.schema_clean import clean_gemini_schema

    for tool in server._tool_manager.list_tools():
        tool.parameters = clean_gemini_schema(tool.parameters)

    return server, runtime


def http_app(
    config: Config,
    runtime: Runtime | None = None,
    *,
    audit_path: str = "",
    disable_sandbox: bool = False,
    sandbox_ro: list[str] | tuple[str, ...] = (),
) -> tuple[Starlette, Endpoint, Runtime]:
    endpoint = resolve_endpoint(config)
    server, runtime = build_server(
        config,
        endpoint,
        runtime,
        audit_path=audit_path,
        disable_sandbox=disable_sandbox,
        sandbox_ro=sandbox_ro,
    )
    app = server.streamable_http_app(
        streamable_http_path="/mcp",
        json_response=True,
        stateless_http=False,
        transport_security=TransportSecuritySettings(
            allowed_hosts=list(endpoint.allowed_hosts),
            allowed_origins=list(endpoint.allowed_origins),
        ),
        host=endpoint.listen_host,
    )
    # The MCP SDK reads client_id from the form even for HTTP Basic. Gemini Web
    # sends Basic and omits client_id from the body; copy those credentials in
    # before the SDK authenticator runs.
    app.add_middleware(BasicClientFormMiddleware)
    return app, endpoint, runtime


def serve(
    config: Config,
    sock=None,
    *,
    audit_path: str = "",
    disable_sandbox: bool = False,
    sandbox_ro: list[str] | tuple[str, ...] = (),
) -> None:
    import uvicorn

    from gemini_hands.i18n import apply_config_language

    apply_config_language(config.language)
    app, endpoint, runtime = http_app(
        config,
        audit_path=audit_path,
        disable_sandbox=disable_sandbox,
        sandbox_ro=sandbox_ro,
    )
    server_config = uvicorn.Config(
        app,
        host=endpoint.listen_host,
        port=endpoint.listen_port,
        log_level="info",
    )
    server = uvicorn.Server(server_config)
    sockets = [sock] if sock is not None else None
    try:
        server.run(sockets=sockets)
    finally:
        runtime.kill_all()


def build_stdio_server(
    hold_ms: int,
    workspace: str | None = None,
    *,
    audit_path: str = "",
    disable_sandbox: bool = False,
    sandbox_ro: list[str] | tuple[str, ...] = (),
) -> tuple[MCPServer, Runtime]:
    """Build the stdio MCP server. Does not start the transport."""
    runtime = Runtime(hold_ms, workspace)
    _apply_runtime_policy(runtime, audit_path, disable_sandbox, sandbox_ro)
    server = MCPServer(
        name="gemini-hands",
        title=TITLE,
        description=SERVER_DESCRIPTION,
        instructions=instructions(runtime.workspace_root(), runtime),
        icons=server_icons(None),
    )
    mount_tools(server, runtime)

    @server.tool(
        name="server_info",
        description="Report that this process speaks MCP over stdin and stdout.",
        annotations=_read_only("Server Info"),
    )
    def server_info(ctx: Context) -> str | list[TextContent]:
        session = runtime.session(_session_id(ctx))
        text = json.dumps(
            {"transport": "stdio", "local": True, "sandbox": runtime.sandbox_mode()},
            ensure_ascii=False,
        )
        return finish_tool(runtime, session, "server_info", {}, text)

    from gemini_hands.schema_clean import clean_gemini_schema

    for tool in server._tool_manager.list_tools():
        tool.parameters = clean_gemini_schema(tool.parameters)
    return server, runtime


def serve_stdio(
    hold_ms: int,
    workspace: str | None = None,
    *,
    audit_path: str = "",
    disable_sandbox: bool = False,
    sandbox_ro: list[str] | tuple[str, ...] = (),
) -> None:
    """Speak MCP on stdin and stdout. Human logs stay on stderr."""
    server, runtime = build_stdio_server(
        hold_ms,
        workspace,
        audit_path=audit_path,
        disable_sandbox=disable_sandbox,
        sandbox_ro=sandbox_ro,
    )
    try:
        server.run(transport="stdio")
    finally:
        runtime.kill_all()


def _apply_runtime_policy(
    runtime: Runtime,
    audit_path: str,
    disable_sandbox: bool,
    sandbox_ro: list[str] | tuple[str, ...] = (),
) -> None:
    if disable_sandbox:
        runtime.set_sandbox(False)
    if sandbox_ro:
        runtime.set_sandbox_read_only(list(sandbox_ro))
    if audit_path:
        runtime.set_audit_log(audit_path)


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
