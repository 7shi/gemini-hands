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
