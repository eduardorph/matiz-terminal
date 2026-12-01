"""Connection to matiz-core, the session daemon (started if it is not running)."""
from __future__ import annotations

import os
import shutil
import socket
import subprocess
import time
from pathlib import Path

from . import protocol as P

PROJECT_ROOT = str(Path(__file__).resolve().parent.parent)


def _try_connect() -> socket.socket | None:
    s = socket.socket(socket.AF_UNIX, socket.SOCK_STREAM)
    try:
        s.connect(str(P.socket_path()))
        return s
    except OSError:
        s.close()
        return None


def core_binary() -> str | None:
    """matiz-core: $MATIZ_CORE, bin/matiz-core or on PATH."""
    env = os.environ.get("MATIZ_CORE")
    for cand in (env, str(Path(PROJECT_ROOT) / "bin" / "matiz-core"), shutil.which("matiz-core")):
        if cand and os.path.isfile(cand) and os.access(cand, os.X_OK):
            return cand
    return None


def start_daemon():
    core = core_binary()
    if not core:
        raise OSError("matiz-core not found (build it with: make -C core)")
    # --detach: the daemon is independent from the window (survives closing it)
    subprocess.run([core, "daemon", "--detach"], stdin=subprocess.DEVNULL, check=False)


def connect(timeout: float = 4.0) -> socket.socket:
    s = _try_connect()
    if s:
        return s
    start_daemon()
    deadline = time.monotonic() + timeout
    while time.monotonic() < deadline:
        s = _try_connect()
        if s:
            return s
        time.sleep(0.05)
    raise OSError("could not connect to matiz-core")


def query(req: dict, timeout: float = 1.0) -> dict | None:
    """One-shot query to matiz-core (op "info", "usage", "sessions"...).
    None if the daemon is not running."""
    import json
    s = _try_connect()
    if not s:
        return None
    try:
        s.settimeout(timeout)
        s.sendall(P.jframe(b"Q", req))
        dec = P.Decoder()
        while True:
            data = s.recv(65536)
            if not data:
                return None
            for kind, payload in dec.feed(data):
                if kind == b"A":
                    return json.loads(payload)
    except (OSError, ValueError):
        return None
    finally:
        s.close()


# When the daemon does not answer, stop asking for a few seconds instead of
# waiting for the timeout on every probe (it is restarted by the panes).
_core_down_until = 0.0
CORE_RETRY_S = 5.0


def core_query(req: dict, timeout: float = 1.0) -> dict | None:
    """query() with a short back-off while the daemon is not answering.
    Answers carrying "error" are returned as they are."""
    global _core_down_until
    if time.monotonic() < _core_down_until:
        return None
    ans = query(req, timeout)
    if ans is None:
        _core_down_until = time.monotonic() + CORE_RETRY_S
    return ans
