# -*- mode: python ; coding: utf-8 -*-
"""One-file console build of gemini-hands.

Run from the repository root:

    uv run --with pyinstaller pyinstaller --noconfirm --clean packaging/gemini-hands.spec
"""

from importlib.util import find_spec
from pathlib import Path

from PyInstaller.utils.hooks import collect_all, collect_submodules

root = Path(SPECPATH).resolve().parent
entry = root / "packaging" / "entry.py"

datas: list = []
binaries: list = []
hiddenimports = collect_submodules("gemini_hands")

def _include_submodule(name: str) -> bool:
    # mcp.cli is an optional extra (the `typer` package) and exits on import when it is absent.
    return name != "mcp.cli" and not name.startswith("mcp.cli.")


for package in ("textual", "mcp", "rich", "starlette", "uvicorn", "anyio", "pydantic"):
    if find_spec(package) is None:
        continue
    pkg_datas, pkg_binaries, pkg_hidden = collect_all(package, filter_submodules=_include_submodule)
    datas += pkg_datas
    binaries += pkg_binaries
    hiddenimports += pkg_hidden

a = Analysis(
    [str(entry)],
    pathex=[str(root / "src")],
    binaries=binaries,
    datas=datas,
    hiddenimports=hiddenimports,
    hookspath=[],
    hooksconfig={},
    runtime_hooks=[],
    excludes=[],
    noarchive=False,
    optimize=0,
)
pyz = PYZ(a.pure)

exe = EXE(
    pyz,
    a.scripts,
    a.binaries,
    a.datas,
    [],
    name="gemini-hands",
    debug=False,
    bootloader_ignore_signals=False,
    strip=False,
    upx=False,
    console=True,
    disable_windowed_traceback=False,
    argv_emulation=False,
    target_arch=None,
    codesign_identity=None,
    entitlements_file=None,
)
