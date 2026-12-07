"""Copy HTTP Basic client credentials into a token-request form.

The MCP Python SDK's token handler always requires ``client_id`` in the form
body. ``client_secret_basic`` then also checks ``Authorization: Basic``, and
``client_secret_post`` reads the secret from the form. Gemini Web sends Basic
and leaves ``client_id`` out of the body, which that handler rejects before it
looks at the header. Filling the missing form fields from Basic lets both
registered methods succeed without changing the secret check.
"""

from __future__ import annotations

import base64
import binascii
from collections import deque
from urllib.parse import parse_qsl, quote_plus, unquote_plus, urlencode

from starlette.datastructures import Headers
from starlette.types import ASGIApp, Message, Receive, Scope, Send

_MAX_BODY = 1 << 20


class BasicClientFormMiddleware:
    def __init__(self, app: ASGIApp) -> None:
        self.app = app

    async def __call__(self, scope: Scope, receive: Receive, send: Send) -> None:
        if scope["type"] != "http" or scope.get("method") != "POST" or scope.get("path") != "/token":
            await self.app(scope, receive, send)
            return
        body, rest, too_big, more = await _read_body(receive)
        updated = body
        if not too_big:
            headers = Headers(scope=scope)
            updated = merge_basic_client(body, headers.get("content-type", ""), headers.get("authorization", ""))
            if updated != body:
                _set_header(scope, "content-length", str(len(updated)))
        await self.app(scope, _replay(updated, rest, receive, more), send)


def merge_basic_client(body: bytes, content_type: str, authorization: str) -> bytes:
    """Add client_id and client_secret from Basic when the form omitted them."""
    if len(body) > _MAX_BODY:
        return body
    media = content_type.split(";", 1)[0].strip().lower()
    if media and media not in {"application/x-www-form-urlencoded"}:
        return body
    parsed = _parse_basic(authorization)
    if parsed is None:
        return body
    client_id, client_secret = parsed
    try:
        text = body.decode("utf-8")
    except UnicodeDecodeError:
        return body
    pairs = parse_qsl(text, keep_blank_values=True)
    present = {key for key, _ in pairs}
    if "client_id" not in present and client_id:
        pairs.append(("client_id", client_id))
    if "client_secret" not in present and client_secret:
        pairs.append(("client_secret", client_secret))
    return urlencode(pairs).encode("utf-8")


def _parse_basic(authorization: str) -> tuple[str, str] | None:
    scheme, _, rest = authorization.strip().partition(" ")
    if scheme.lower() != "basic" or not rest:
        return None
    try:
        padded = rest.strip()
        padded += "=" * (-len(padded) % 4)
        raw = base64.b64decode(padded)
        decoded = raw.decode("utf-8")
    except (binascii.Error, UnicodeDecodeError, ValueError):
        return None
    user, sep, password = decoded.partition(":")
    if not sep:
        return None
    # Form encoding uses "+" for space; percent-encoding is accepted too.
    return unquote_plus(user), unquote_plus(password)


def _set_header(scope: Scope, name: str, value: str) -> None:
    encoded = name.lower().encode("latin-1")
    headers = [(key, item) for key, item in scope.get("headers", []) if key.lower() != encoded]
    headers.append((encoded, value.encode("latin-1")))
    scope["headers"] = headers


async def _read_body(receive: Receive) -> tuple[bytes, list[Message], bool, bool]:
    chunks = bytearray()
    rest: list[Message] = []
    too_big = False
    more = False
    while True:
        message = await receive()
        if message["type"] != "http.request":
            rest.append(message)
            break
        chunks.extend(message.get("body", b""))
        more = bool(message.get("more_body", False))
        if len(chunks) > _MAX_BODY:
            too_big = True
            break
        if not more:
            break
    return bytes(chunks), rest, too_big, more


def _replay(body: bytes, rest: list[Message], receive: Receive, more: bool) -> Receive:
    queue: deque[Message] = deque([{"type": "http.request", "body": body, "more_body": more}, *rest])

    async def replay() -> Message:
        if queue:
            return queue.popleft()
        if more:
            return await receive()
        return {"type": "http.disconnect"}

    return replay


def basic_authorization(client_id: str, client_secret: str) -> str:
    """RFC 6749 §2.3.1 Basic header, for tests and callers that build one."""
    raw = f"{quote_plus(client_id)}:{quote_plus(client_secret)}".encode()
    return "Basic " + base64.b64encode(raw).decode("ascii")
