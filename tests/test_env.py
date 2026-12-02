import unittest

import gi

gi.require_version("Gtk", "4.0")
gi.require_version("Vte", "3.91")
from matiz import pane  # noqa: E402

# What a command run by Claude Code's shell sees (values are made up).
CLAUDE_SHELL = {
    "CLAUDECODE": "1",
    "CLAUDE_CODE_ENTRYPOINT": "cli",
    "CLAUDE_CODE_CHILD_SESSION": "1",
    "CLAUDE_CODE_SESSION_ID": "00000000-0000-0000-0000-000000000000",
    "CLAUDE_PID": "1234",
    "CLAUDE_CODE_MESSAGING_SOCKET": "/run/user/1000/cc-socks/1234.sock",
    "CLAUDE_CODE_MESSAGING_TOKEN": "test-token",
    "CLAUDE_CODE_CHILD_NOTES_DIR": "/tmp/x/started",
    "CLAUDE_CODE_SESSION_ATTENDED": "1",
    "CLAUDE_CODE_EXECPATH": "/opt/claude",
    "CLAUDE_CODE_SKIP_PROMPT_HISTORY": "1",
    "CLAUDE_EFFORT": "medium",
    "AI_AGENT": "claude-code",
}


def as_dict(env):
    return dict(e.split("=", 1) for e in env)


class TabEnv(unittest.TestCase):
    def test_claude_session_markers_do_not_reach_tabs(self):
        # Matiz restarted from a Claude Code shell: a Claude started in a tab
        # must not think it is a child session (it would not save its transcript).
        env = as_dict(pane.tab_env({**CLAUDE_SHELL, "HOME": "/home/u"}, "p1"))
        self.assertEqual(set(env) & set(CLAUDE_SHELL), set())

    def test_keeps_the_rest_and_adds_matiz_vars(self):
        env = as_dict(pane.tab_env({"HOME": "/home/u", "PATH": "/bin",
                                    "CLAUDE_CODE_USE_BEDROCK": "1"}, "p1"))
        self.assertEqual(env["HOME"], "/home/u")
        self.assertEqual(env["PATH"], "/bin")
        # Claude settings the user chose are not session markers: kept
        self.assertEqual(env["CLAUDE_CODE_USE_BEDROCK"], "1")
        self.assertEqual(env["MATIZ_TAB_ID"], "p1")
        self.assertEqual(env["COLORTERM"], "truecolor")


if __name__ == "__main__":
    unittest.main()
