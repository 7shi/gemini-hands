from __future__ import annotations

import unittest
from pathlib import Path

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
            "rm -rf ~root",
            "rm -rf ~opc",
            "rm -rf ~opc/*",
            "rm -rf ~opc/.",
            "rm -rf ~+",
            "rm -rf ~+/..",
            "rm -rf ~-",
            "rm -rf {~,/tmp}",
            "rm -rf {/home/opc,/tmp}",
            "rm -rf /{etc,tmp}",
            "rm -rf ~{opc,root}",
            "{rm,echo} -rf /",
            "rm -{r,v}f /",
            "rm -rf $HOME/.",
            "rm -rf ${HOME}/foo/..",
            "rm -rf ..",
            "rm -rf ../..",
            "rm -rf ../../*",
            "rm -rf foo/../../..",
            "echo hi\nrm -rf /",
            "echo `rm -rf /`",
            'echo "`rm -rf /`"',
            'echo "$(rm -rf /)"',
            "echo $(( $(rm -rf /) ))",
            "rm -rf $'/'",
            r"rm -rf $'\x2f'",
            r"rm -rf $'\057'",
            "$'rm' -rf $'/'",
            "timeout 1 rm -rf /",
            "timeout -s KILL 5s rm -rf /",
            "busybox rm -rf /",
            "stdbuf -oL rm -rf /",
            "stdbuf -o L rm -rf /",
            "env -S 'rm -rf /'",
            "sudo -u root rm -rf /*",
            "bash -lc 'rm -rf /*'",
            "chmod -R 777 /etc",
            "find / -delete",
            r"find / -exec rm -rf {} \;",
            "find / -exec rm -f {} +",
            r"find ~ -exec rm -rf {} \;",
            r"find /tmp/app -exec rm -rf / \;",
            "git -c alias.x='!rm -rf /' x",
            "git -c alias.x='reset --hard' x",
            "git -c core.sshCommand='rm -rf /' fetch",
            "echo / | xargs rm -rf",
            "echo ~root | xargs rm -rf",
            "printf '/\\n/tmp\\n' | xargs rm -rf",
            "printf '\\x2f\\n' | xargs rm -rf",
            "printf '/\\0/tmp\\0' | xargs -0 rm -rf",
            "echo -e '/\\n/tmp' | xargs rm -rf",
            "echo / | xargs -I {} rm -rf {}",
            "find / | xargs rm -rf",
            "find / | xargs rm -f",
            "cat targets.txt | xargs rm -rf",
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

    def test_fails_closed_on_unparseable_syntax_or_deep_nesting(self) -> None:
        nested = "sh -c \"sh -c 'sh -c \\\"sh -c \\\\\\'sh -c echo\\\\\\'\\\"'\""
        unparseable = [
            "echo 'unclosed quote",
            'echo "unclosed double',
            "echo `unclosed backtick",
            "echo $(unclosed subshell",
            "echo $'unclosed ansi",
            nested,
        ]
        for command in unparseable:
            with self.subTest(command=command):
                self.assertIsNotNone(destructive_reason(command))
                with self.assertRaises(ToolError):
                    refuse_destructive(command, False)
                refuse_destructive(command, True)

    def test_workspace_relative_parent_checks(self) -> None:
        self.assertIsNotNone(destructive_reason("rm -rf ../alice", workspace=Path("/home/opc")))
        self.assertIsNone(destructive_reason("rm -rf ../sibling", workspace=Path("/tmp/a/b/c")))
        self.assertIsNotNone(destructive_reason("rm -rf ../..", workspace=Path("/tmp/a/b/c")))

    def test_allows_ordinary_commands(self) -> None:
        safe = [
            "rm -rf ~/project/build",
            "rm -rf ~opc/project/build",
            "rm -rf /tmp/my-app/{dist,build}",
            "rm -rf /tmp/my-app/dist",
            "echo 'line1\nrm -rf /'",
            "echo '`rm -rf /`'",
            "printf $'hello\\nworld'",
            "echo $((1 + 2))",
            "git add .",
            "git status",
            "git -c core.pager=cat log",
            "git -c user.name=Alice commit -m hi",
            "git push --force-with-lease origin feat",
            "find /tmp/my-app -name '*.tmp' -delete",
            r"find /tmp/my-app -name '*.tmp' -exec rm -f {} \;",
            "find /tmp/my-app -name 'build' | xargs rm -rf",
            "echo /tmp/my-app/dist | xargs rm -rf",
        ]
        for command in safe:
            with self.subTest(command=command):
                self.assertIsNone(destructive_reason(command))


if __name__ == "__main__":
    unittest.main()
