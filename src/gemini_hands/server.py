from __future__ import annotations

import json

from mcp.server.auth.settings import AuthSettings, ClientRegistrationOptions
from mcp.server.mcpserver import MCPServer
from mcp.server.transport_security import TransportSecuritySettings
from pydantic import AnyHttpUrl
from starlette.applications import Starlette
from starlette.requests import Request
from starlette.responses import JSONResponse

from gemini_hands.auth import load_owner_token
from gemini_hands.branding import TITLE, mount_icons, server_icons
from gemini_hands.config import Config, Endpoint, config_dir, resolve_endpoint
from gemini_hands.oauth_provider import OwnerOAuthProvider
from gemini_hands.runtime import Runtime
from gemini_hands.tools import instructions, mount_tools
from gemini_hands.web import WebGate, mount_approval, mount_web


def build_server(config: Config, endpoint: Endpoint, runtime: Runtime | None = None) -> tuple[MCPServer, Runtime]:
    base = endpoint.public_base_url or endpoint.local_base_url
    remote = endpoint.connect != "local"
    runtime = runtime or Runtime(
        config.hold_ms,
        config.workspace,
        require_web_approval=remote,
        approval_url=f"{base}/web" if remote else None,
    )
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

    @server.tool(name="server_info", description="Report how this machine is reachable. Does not read files or run commands.")
    def server_info() -> str:
        return json.dumps(
            {
                "connect": endpoint.connect,
                "localMcp": f"{endpoint.local_base_url}/mcp",
                "publicMcp": f"{endpoint.public_base_url}/mcp" if endpoint.public_base_url else None,
                "workspace": config.workspace,
            },
            ensure_ascii=False,
        )

    from gemini_hands.schema_clean import clean_gemini_schema

    for tool in server._tool_manager.list_tools():
        tool.parameters = clean_gemini_schema(tool.parameters)

    return server, runtime


def http_app(config: Config, runtime: Runtime | None = None) -> tuple[Starlette, Endpoint, Runtime]:
    endpoint = resolve_endpoint(config)
    server, runtime = build_server(config, endpoint, runtime)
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
    return app, endpoint, runtime


def serve(config: Config, sock=None) -> None:
    import uvicorn

    from gemini_hands.i18n import apply_config_language

    apply_config_language(config.language)
    app, endpoint, runtime = http_app(config)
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


def build_stdio_server(hold_ms: int, workspace: str | None = None) -> tuple[MCPServer, Runtime]:
    """Build the stdio MCP server. Does not start the transport."""
    runtime = Runtime(hold_ms, workspace)
    server = MCPServer(
        name="gemini-hands",
        title=TITLE,
        instructions=instructions(runtime.workspace_root(), runtime),
        icons=server_icons(None),
    )
    mount_tools(server, runtime)

    @server.tool(name="server_info", description="Report that this process speaks MCP over stdin and stdout.")
    def server_info() -> str:
        return json.dumps({"transport": "stdio", "local": True}, ensure_ascii=False)

    from gemini_hands.schema_clean import clean_gemini_schema

    for tool in server._tool_manager.list_tools():
        tool.parameters = clean_gemini_schema(tool.parameters)
    return server, runtime


def serve_stdio(hold_ms: int, workspace: str | None = None) -> None:
    """Speak MCP on stdin and stdout. Human logs stay on stderr."""
    server, runtime = build_stdio_server(hold_ms, workspace)
    try:
        server.run(transport="stdio")
    finally:
        runtime.kill_all()
