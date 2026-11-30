from __future__ import annotations

import sys
import unittest
from unittest import mock

from gemini_hands import code_mode
from gemini_hands._worker_flag import WORKER_FLAG


class WorkerCommandTests(unittest.TestCase):
    def test_source_checkout_launches_the_worker_script(self) -> None:
        command = code_mode.worker_command()
        self.assertEqual(command[0], sys.executable)
        self.assertTrue(command[1].endswith("_code_worker.py"))
        self.assertNotIn(WORKER_FLAG, command)

    def test_frozen_build_reexecutes_itself(self) -> None:
        with (
            mock.patch.object(code_mode.sys, "frozen", True, create=True),
            mock.patch.object(code_mode.sys, "executable", "/usr/local/bin/gemini-hands"),
        ):
            self.assertEqual(
                code_mode.worker_command(),
                ["/usr/local/bin/gemini-hands", WORKER_FLAG],
            )


if __name__ == "__main__":
    unittest.main()
