from __future__ import annotations

import unittest
from unittest.mock import patch

from gemini_hands.auth import copy_to_clipboard


class AuthTests(unittest.TestCase):
    def test_copy_to_clipboard_uses_the_first_available_tool(self) -> None:
        with patch(
            "gemini_hands.auth.shutil.which",
            side_effect=lambda name: "/usr/bin/pbcopy" if name == "pbcopy" else None,
        ), patch("gemini_hands.auth.subprocess.run") as run:
            run.return_value.returncode = 0
            self.assertTrue(copy_to_clipboard("secret-token"))
        run.assert_called_once()
        self.assertEqual(run.call_args.args[0], ["pbcopy"])
        self.assertEqual(run.call_args.kwargs["input"], "secret-token")

    def test_copy_to_clipboard_is_false_when_no_tool_exists(self) -> None:
        with patch("gemini_hands.auth.shutil.which", return_value=None):
            self.assertFalse(copy_to_clipboard("secret-token"))

    def test_corrupt_auth_file_raises_config_error(self) -> None:
        import tempfile
        from pathlib import Path

        from gemini_hands.auth import ensure_owner_token
        from gemini_hands.config import ConfigError

        with tempfile.TemporaryDirectory() as home:
            Path(home, "auth.json").write_text("{bad json", encoding="utf-8")
            with self.assertRaises(ConfigError):
                ensure_owner_token({"GEMINI_HANDS_HOME": home})

    def test_new_auth_file_is_mode_600(self) -> None:
        import stat
        import tempfile
        from pathlib import Path

        from gemini_hands.auth import ensure_owner_token

        with tempfile.TemporaryDirectory() as home:
            token, created = ensure_owner_token({"GEMINI_HANDS_HOME": home})
            self.assertTrue(created)
            self.assertGreaterEqual(len(token), 16)
            mode = stat.S_IMODE(Path(home, "auth.json").stat().st_mode)
            self.assertEqual(mode, 0o600)
