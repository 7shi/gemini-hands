from __future__ import annotations

import unittest

from mcp.server.mcpserver.exceptions import ToolError

from gemini_hands.guard import destructive_reason, refuse_destructive


class GuardTests(unittest.TestCase):
    def test_refuses_root_wildcards_and_home_variants(self) -> None:
        dangerous = [
            "rm -rf /",
            "rm -rf /*",
            "rm -rf /*/",
            "rm -rf ~",
            "rm -rf ~/*",
            "rm -rf ~/.",
            "rm -rf $HOME/.",
            "rm -rf ${HOME}/foo/..",
            "sudo -u root rm -rf /*",
            "bash -lc 'rm -rf /*'",
            "chmod -R 777 /etc",
            "find / -delete",
            "git --work-tree /repo reset --hard",
            "git clean -fd",
            "git push --force origin main",
            "git push origin +main",
            "mkfs.ext4 /dev/sdb",
            "dd if=/dev/zero of=/dev/sda",
            "shutdown -h now",
        ]
        for command in dangerous:
            with self.subTest(command=command):
                self.assertIsNotNone(destructive_reason(command))
                with self.assertRaises(ToolError):
                    refuse_destructive(command, False)
                refuse_destructive(command, True)

    def test_allows_ordinary_commands(self) -> None:
        safe = [
            "rm -rf ~/project/build",
            "rm -rf /tmp/my-app/dist",
            "git add .",
            "git status",
            "git push --force-with-lease origin feat",
            "find /tmp/my-app -name '*.tmp' -delete",
        ]
        for command in safe:
            with self.subTest(command=command):
                self.assertIsNone(destructive_reason(command))


if __name__ == "__main__":
    unittest.main()
