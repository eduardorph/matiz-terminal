"""AI tool usage, collected by matiz-core (read-only, from the data the
tools themselves write to disk; nothing leaves the machine)."""
from __future__ import annotations

from dataclasses import dataclass, field

from . import client
from .i18n import N_, _, fmt_decimal

# Notes and limit names come from matiz-core untranslated (msgid + args);
# listed here so xgettext keeps them in the catalog.
_CORE_MSGIDS = (
    N_("Plan limits do not apply to this login (API key, Bedrock or Vertex)."),
    N_("Could not read the database: {error}"),
    N_("Read error: {error}"),
    N_("5h"), N_("Weekly"), N_("Weekly (Opus)"), N_("Weekly (Sonnet)"), N_("Weekly (apps)"),
    N_("Short window"),
)


@dataclass
class Agg:
    messages: int = 0
    inp: int = 0
    out: int = 0
    cache_read: int = 0
    cache_write: int = 0
    cost: float | None = None

    @property
    def total(self) -> int:
        return self.inp + self.out + self.cache_read + self.cache_write


@dataclass
class ToolUsage:
    id: str
    name: str
    installed: bool
    has_data: bool = False
    windows: dict[str, Agg] = field(default_factory=dict)   # "5h", "today", "7d"
    models: list[tuple[str, int]] = field(default_factory=list)  # last 7 days
    hourly: list[int] = field(default_factory=lambda: [0] * 24)  # last 24 h (tokens)
    active: int = 0
    busy: int = 0
    limits: list[dict] = field(default_factory=list)  # [{"name","pct","resets_at"}]
    note: str | None = None
    last_used: float | None = None
    auth: dict | None = None            # {"logged_in", "plan"} via the official CLI
    limits_enabled: bool = False        # Claude: statusLine wrapper installed
    limits_updated: float | None = None
    limits_seen: bool = False           # Claude: limits were ever recorded (even if now disabled)
    accounts: list[dict] = field(default_factory=list)  # saved logins [{"id","label","detail","active"}]
    accounts_note: str | None = None


def _from_core(d: dict) -> ToolUsage:
    """ToolUsage from matiz-core's JSON ("usage" query)."""
    agg_fields = ("messages", "inp", "out", "cache_read", "cache_write", "cost")
    note = d.get("note")
    if note:
        note = _(note["msgid"]).format(**(note.get("args") or {}))
    t = ToolUsage(
        id=d["id"], name=d["name"], installed=bool(d.get("installed")),
        has_data=bool(d.get("has_data")),
        windows={k: Agg(**{f: (w or {}).get(f, None if f == "cost" else 0) for f in agg_fields})
                 for k, w in (d.get("windows") or {}).items()},
        models=[(m["model"], m["tokens"]) for m in d.get("models") or []],
        hourly=list(d.get("hourly") or [0] * 24),
        active=d.get("active", 0), busy=d.get("busy", 0),
        limits=list(d.get("limits") or []), note=note, last_used=d.get("last_used"),
        auth=d.get("auth"), limits_enabled=bool(d.get("limits_enabled")),
        limits_updated=d.get("limits_updated"), limits_seen=bool(d.get("limits_seen")),
        accounts=list(d.get("accounts") or []), accounts_note=d.get("accounts_note"),
    )
    for k in ("5h", "today", "7d"):
        t.windows.setdefault(k, Agg())
    return t


def collect(refresh_auth: bool = False) -> list[ToolUsage] | None:
    """None if matiz-core is not answering."""
    ans = client.core_query({"op": "usage", "refresh_auth": refresh_auth}, timeout=30)
    if not ans or not isinstance(ans.get("tools"), list):
        return None
    return [_from_core(d) for d in ans["tools"]]


def set_limits(on: bool) -> None:
    """Installs/removes the Claude plan limits relay (matiz-core statusline)."""
    ans = client.core_query({"op": "limits_enable" if on else "limits_disable"}, timeout=5)
    if not ans:
        raise OSError("matiz-core is not running")
    if ans.get("error"):
        raise OSError(ans["error"])


# Commands each tool provides to log in (run in a new tab).
LOGIN_COMMANDS = {"claude": ["claude", "auth", "login"], "codex": ["codex", "login"],
                  "opencode": ["opencode", "auth", "login"]}


def accounts_op(op: str, tool: str, account: str | None = None, label: str | None = None) -> list[dict]:
    """accounts / accounts_switch / accounts_logout / accounts_remove / accounts_rename
    in matiz-core. Returns the updated list; raises OSError on failure."""
    req = {"op": op, "tool": tool}
    if account:
        req["account"] = account
    if label is not None:
        req["label"] = label
    ans = client.core_query(req, timeout=10)
    if not ans:
        raise OSError("matiz-core is not running")
    if ans.get("error"):
        raise OSError(ans["error"])
    return list(ans.get("accounts") or [])


def fmt_tokens(n: int) -> str:
    if n >= 1_000_000_000:
        # Translators: billions of tokens, e.g. "1.9B"; {n} is already formatted
        return _("{n}B").format(n=fmt_decimal(n / 1e9))
    if n >= 1_000_000:
        # Translators: millions of tokens, e.g. "3.4M"; {n} is already formatted
        return _("{n}M").format(n=fmt_decimal(n / 1e6))
    if n >= 1_000:
        # Translators: thousands of tokens, e.g. "1.2k"; {n} is already formatted
        return _("{n}k").format(n=fmt_decimal(n / 1e3))
    return str(n)
