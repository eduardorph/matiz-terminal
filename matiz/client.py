"""Connection to matiz-daemon (starts the daemon if it is not running)."""
from __future__ import annotations

import os
import shutil
import socket
import subprocess
import sys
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
    """matiz-core (Go), if built: $MATIZ_CORE, bin/matiz-core or on PATH.
    MATIZ_CORE=python forces the Python daemon."""
    env = os.environ.get("MATIZ_CORE")
    if env == "python":
        return None
    for cand in (env, str(Path(PROJECT_ROOT) / "bin" / "matiz-core"), shutil.which("matiz-core")):
        if cand and os.path.isfile(cand) and os.access(cand, os.X_OK):
            return cand
    return None


def start_daemon():
    core = core_binary()
    if core:
        subprocess.run([core, "daemon", "--detach"], stdin=subprocess.DEVNULL, check=False)
        return
    rd = P.runtime_dir()
    rd.mkdir(parents=True, exist_ok=True, mode=0o700)
    env = dict(os.environ)
    env["PYTHONPATH"] = PROJECT_ROOT + (":" + env["PYTHONPATH"] if env.get("PYTHONPATH") else "")
    log = open(rd / "daemon.log", "ab")
    # setsid -f: the daemon is independent from the window (survives closing it)
    subprocess.run(
        ["setsid", "-f", sys.executable, "-m", "matiz.daemon"],
        cwd="/", env=env, stdin=subprocess.DEVNULL, stdout=log, stderr=log, check=False,
    )
    log.close()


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
    raise OSError("could not connect to matiz-daemon")


def query(req: dict, timeout: float = 1.0) -> dict | None:
    """One-shot query to matiz-core (op "info", "procs_named", "sessions").
    None if the daemon is not running or does not support queries (Python daemon)."""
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
