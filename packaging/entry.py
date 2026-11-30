"""PyInstaller entry. Branch to the Code Mode worker before importing the CLI."""

from __future__ import annotations

import sys

from gemini_hands._worker_flag import WORKER_FLAG


def main() -> None:
    if WORKER_FLAG in sys.argv:
        sys.argv = [arg for arg in sys.argv if arg != WORKER_FLAG]
        import asyncio

        from gemini_hands._code_worker import _main

        asyncio.run(_main())
        return
    from gemini_hands.cli import main as cli_main

    cli_main()


if __name__ == "__main__":
    main()
