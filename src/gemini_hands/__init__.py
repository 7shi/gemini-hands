"""Package entry. Importing this module stays light so a frozen worker can branch first."""

from __future__ import annotations


def main(argv: list[str] | None = None) -> None:
    from gemini_hands.cli import main as cli_main

    cli_main(argv)


__all__ = ["main"]
