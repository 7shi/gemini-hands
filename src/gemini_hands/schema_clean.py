from __future__ import annotations

from typing import Any

DROPPED = {
    "$schema",
    "$id",
    "$defs",
    "definitions",
    "additionalProperties",
    "propertyNames",
    "title",
}
INT32_MAX = 2_147_483_647


def clean_gemini_schema(node: Any) -> Any:
    """Drop JSON Schema keywords Gemini Web connectors reject."""
    if isinstance(node, list):
        return [clean_gemini_schema(item) for item in node]
    if not isinstance(node, dict):
        return node
    cleaned: dict[str, Any] = {}
    for key, value in node.items():
        if key in DROPPED:
            continue
        if key == "const":
            cleaned["enum"] = [clean_gemini_schema(value)]
            continue
        if key in {"maximum", "minimum"} and isinstance(value, (int, float)) and abs(value) > INT32_MAX:
            continue
        cleaned[key] = clean_gemini_schema(value)
    if "properties" in cleaned and "type" not in cleaned:
        cleaned["type"] = "object"
    return cleaned
