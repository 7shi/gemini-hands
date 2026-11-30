from __future__ import annotations

import base64
import functools
import math
import struct
import zlib
from urllib.parse import quote

from mcp.server.mcpserver import MCPServer
from mcp_types import Icon
from starlette.requests import Request
from starlette.responses import Response

ICON_SIZE = 512
TITLE = "Gemini Hands"
ICON_SVG = """<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 512 512" role="img" aria-label="Gemini Hands">
  <rect width="512" height="512" rx="112" fill="#123047"/>
  <g fill="#F6C945">
    <ellipse cx="256" cy="318" rx="108" ry="128"/>
    <rect x="198" y="78" width="38" height="210" rx="19"/>
    <rect x="244" y="54" width="40" height="230" rx="20"/>
    <rect x="292" y="78" width="36" height="205" rx="18"/>
    <rect x="336" y="118" width="32" height="170" rx="16"/>
    <ellipse cx="148" cy="278" rx="42" ry="72"/>
  </g>
  <path fill="#F4F1DE" d="M412 78l18 44 48 10-38 30 12 46-40-26-40 26 12-46-38-30 48-10z"/>
</svg>
"""
_BG = (18, 48, 71, 255)
_HAND = (246, 201, 69, 255)
_SPARK = (244, 241, 222, 255)


def _chunk(tag: bytes, data: bytes) -> bytes:
    return struct.pack(">I", len(data)) + tag + data + struct.pack(">I", zlib.crc32(tag + data) & 0xFFFFFFFF)


def encode_png(width: int, height: int, pixels: bytearray) -> bytes:
    raw = bytearray()
    row = width * 4
    for y in range(height):
        raw.append(0)
        raw.extend(pixels[y * row : (y + 1) * row])
    return b"".join(
        (
            b"\x89PNG\r\n\x1a\n",
            _chunk(b"IHDR", struct.pack(">IIBBBBB", width, height, 8, 6, 0, 0, 0)),
            _chunk(b"IDAT", zlib.compress(bytes(raw), 9)),
            _chunk(b"IEND", b""),
        )
    )


def _put(pixels: bytearray, width: int, x: int, y: int, color: tuple[int, int, int, int]) -> None:
    if 0 <= x < width and 0 <= y < width:
        index = (y * width + x) * 4
        pixels[index : index + 4] = bytes(color)


def _fill_rect(pixels: bytearray, width: int, x0: int, y0: int, x1: int, y1: int, color: tuple[int, int, int, int]) -> None:
    for y in range(max(0, y0), min(width, y1 + 1)):
        for x in range(max(0, x0), min(width, x1 + 1)):
            _put(pixels, width, x, y, color)


def _fill_circle(pixels: bytearray, width: int, cx: int, cy: int, radius: int, color: tuple[int, int, int, int]) -> None:
    r2 = radius * radius
    for y in range(max(0, cy - radius), min(width, cy + radius + 1)):
        dy = y - cy
        for x in range(max(0, cx - radius), min(width, cx + radius + 1)):
            dx = x - cx
            if dx * dx + dy * dy <= r2:
                _put(pixels, width, x, y, color)


def _fill_round_rect(
    pixels: bytearray,
    width: int,
    x0: int,
    y0: int,
    x1: int,
    y1: int,
    radius: int,
    color: tuple[int, int, int, int],
) -> None:
    radius = min(radius, (x1 - x0) // 2, (y1 - y0) // 2)
    _fill_rect(pixels, width, x0 + radius, y0, x1 - radius, y1, color)
    _fill_rect(pixels, width, x0, y0 + radius, x1, y1 - radius, color)
    _fill_circle(pixels, width, x0 + radius, y0 + radius, radius, color)
    _fill_circle(pixels, width, x1 - radius, y0 + radius, radius, color)
    _fill_circle(pixels, width, x0 + radius, y1 - radius, radius, color)
    _fill_circle(pixels, width, x1 - radius, y1 - radius, radius, color)


def _fill_ellipse(pixels: bytearray, width: int, cx: int, cy: int, rx: int, ry: int, color: tuple[int, int, int, int]) -> None:
    rx2 = rx * rx
    ry2 = ry * ry
    for y in range(max(0, cy - ry), min(width, cy + ry + 1)):
        dy = y - cy
        for x in range(max(0, cx - rx), min(width, cx + rx + 1)):
            dx = x - cx
            if dx * dx * ry2 + dy * dy * rx2 <= rx2 * ry2:
                _put(pixels, width, x, y, color)


def _star(pixels: bytearray, width: int, cx: int, cy: int, outer: int, inner: int, color: tuple[int, int, int, int]) -> None:
    points: list[tuple[float, float]] = []
    for i in range(8):
        angle = math.radians(-90 + i * 45)
        radius = outer if i % 2 == 0 else inner
        points.append((cx + radius * math.cos(angle), cy + radius * math.sin(angle)))
    min_x = max(0, int(cx - outer))
    max_x = min(width - 1, int(cx + outer))
    min_y = max(0, int(cy - outer))
    max_y = min(width - 1, int(cy + outer))
    for y in range(min_y, max_y + 1):
        for x in range(min_x, max_x + 1):
            inside = False
            j = len(points) - 1
            for i, (px, py) in enumerate(points):
                qx, qy = points[j]
                if ((py > y) != (qy > y)) and (x < (qx - px) * (y - py) / (qy - py + 1e-9) + px):
                    inside = not inside
                j = i
            if inside:
                _put(pixels, width, x, y, color)


def render_icon_png(size: int = ICON_SIZE) -> bytes:
    pixels = bytearray(size * size * 4)
    scale = size / ICON_SIZE
    def s(value: int) -> int:
        return int(value * scale)

    _fill_round_rect(pixels, size, 0, 0, size - 1, size - 1, s(112), _BG)
    _fill_ellipse(pixels, size, s(256), s(318), s(108), s(128), _HAND)
    _fill_round_rect(pixels, size, s(198), s(78), s(236), s(288), s(19), _HAND)
    _fill_round_rect(pixels, size, s(244), s(54), s(284), s(284), s(20), _HAND)
    _fill_round_rect(pixels, size, s(292), s(78), s(328), s(283), s(18), _HAND)
    _fill_round_rect(pixels, size, s(336), s(118), s(368), s(288), s(16), _HAND)
    _fill_ellipse(pixels, size, s(148), s(278), s(42), s(72), _HAND)
    _star(pixels, size, s(412), s(118), s(48), s(20), _SPARK)
    return encode_png(size, size, pixels)


@functools.cache
def icon_png() -> bytes:
    return render_icon_png()


@functools.cache
def icon_png_data_uri() -> str:
    return "data:image/png;base64," + base64.b64encode(icon_png()).decode("ascii")


ICON_SVG_DATA_URI = "data:image/svg+xml," + quote(ICON_SVG.strip(), safe="")


def __getattr__(name: str) -> object:
    if name == "ICON_PNG":
        return icon_png()
    if name == "ICON_PNG_DATA_URI":
        return icon_png_data_uri()
    raise AttributeError(f"module {__name__!r} has no attribute {name!r}")


def server_icons(public_base: str | None) -> list[Icon]:
    png_src = f"{public_base.rstrip('/')}/icon.png" if public_base else icon_png_data_uri()
    return [
        Icon(src=png_src, mime_type="image/png", sizes=["512x512"]),
        Icon(src=ICON_SVG_DATA_URI, mime_type="image/svg+xml", sizes=["any"]),
    ]


def mount_icons(server: MCPServer) -> None:
    async def png(_request: Request) -> Response:
        return Response(icon_png(), media_type="image/png")

    async def svg(_request: Request) -> Response:
        return Response(ICON_SVG.strip(), media_type="image/svg+xml")

    server.custom_route("/icon.png", ["GET", "HEAD"], name="icon-png")(png)
    server.custom_route("/favicon.png", ["GET", "HEAD"], name="favicon-png")(png)
    server.custom_route("/favicon.ico", ["GET", "HEAD"], name="favicon-ico")(png)
    server.custom_route("/icon.svg", ["GET", "HEAD"], name="icon-svg")(svg)
