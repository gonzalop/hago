"""Record what Home Assistant's recorder does to a database at startup and shutdown.

Usage: recorder_cases.py <out dir> <schema dir> [mariadb server url]
       recorder_cases.py open <sqlite config dir | mariadb server url> <out.json>

Runs the real recorder (async_setup_component, as HA's own recorder tests do)
through a few scenarios on a fresh database each, and writes
<out dir>/<backend>.json with, per scenario:

- the schema as the server reports it (sqlite_master, or SHOW CREATE TABLE
  on MariaDB) and the persistent PRAGMAs (SQLite),
- the rows of the bookkeeping tables (schema_changes, statistics_runs,
  recorder_runs, migration_changes), datetimes reduced to their shape
  (digits replaced by "n") plus a few derived facts,
- the database files in the config dir (SQLite),
- the recorder's and setup's log lines (WARNING and up) and the persistent
  notifications.

The CREATE statements the recorder executes on the first scenario are written
to <schema dir>/schema_<dialect>.sql (hago embeds them).

The open form starts HA once on an existing database (the cross-open check
of internal/recorder's TestInterop) and writes that step's snapshot.

The MariaDB run needs a throwaway server (the url names the server, without a
database: mysql://root:pw@127.0.0.1:3306); the database hago_golden on it is
dropped and recreated per scenario.
"""

import asyncio
import datetime as dt
import json
import logging
import os
import pathlib
import re
import sqlite3
import sys
import tempfile
import time
from typing import Any

from pytest_homeassistant.common import async_test_home_assistant  # noqa: E402
from sqlalchemy import create_engine, event, text  # noqa: E402
from sqlalchemy.engine import Engine  # noqa: E402

from homeassistant.components.persistent_notification.helpers import (  # noqa: E402
    _async_get_or_create_notifications,
)
from homeassistant.components.recorder import get_instance  # noqa: E402
from homeassistant.helpers import recorder as recorder_helper  # noqa: E402
from homeassistant.setup import async_setup_component  # noqa: E402

DB_FILE = "home-assistant_v2.db"
MARIADB_DB = "hago_golden"
BOOKKEEPING = {
    "schema_changes": ("change_id", ["change_id", "schema_version", "changed"]),
    "statistics_runs": ("run_id", ["run_id", "start"]),
    "recorder_runs": ("run_id", ["run_id", "start", "end", "closed_incorrect", "created"]),
    "migration_changes": ("migration_id", ["migration_id", "version"]),
}
DATETIME_COLS = {"changed", "start", "end", "created"}


class Capture(logging.Handler):
    """Keep the WARNING and up records of the recorder and setup loggers."""

    def __init__(self) -> None:
        super().__init__(logging.WARNING)
        self.lines: list[list[str]] = []
        self.replace: list[tuple[str, str]] = []

    def emit(self, record: logging.LogRecord) -> None:
        msg = record.getMessage()
        for old, new in self.replace:
            msg = msg.replace(old, new)
        self.lines.append([record.levelname, record.name, shape(msg)])


def shape(s: str) -> str:
    """Reduce the timestamps in s to their shape."""
    s = re.sub(r"\d{4}-\d\d-\d\d[ T]\d\d:\d\d:\d\d(\.\d+)?(\+\d\d:\d\d)?", lambda m: re.sub(r"\d", "n", m[0]), s)
    return s


def wait_period() -> None:
    """Stay clear of a 5-minute boundary: crossing one makes the recorder
    compile statistics, which adds statistics_runs rows."""
    now = time.time()
    if now % 300 > 240:
        time.sleep(300 - now % 300 + 1)


class Backend:
    name: str
    dialect: str

    def url(self) -> str: ...
    def reset(self) -> None: ...
    def exec(self, sql: str) -> None: ...
    def query(self, sql: str) -> list[tuple]: ...
    def schema(self) -> Any: ...
    def files(self) -> list[str]: return []

    def bookkeeping(self) -> dict[str, list[dict[str, Any]]]:
        out = {}
        cast = "TEXT" if self.dialect == "sqlite" else "CHAR"
        for table, (order, cols) in BOOKKEEPING.items():
            sel = ", ".join(
                f"CAST({self.q(c)} AS {cast})" if c in DATETIME_COLS else self.q(c) for c in cols
            )
            rows = []
            for r in self.query(f"SELECT {sel} FROM {table} ORDER BY {order}"):  # noqa: S608
                row = {}
                for c, v in zip(cols, r, strict=True):
                    if c in DATETIME_COLS and v is not None:
                        row[c + "_aligned"] = bool(re.fullmatch(r".* \d\d:\d[05]:00(\.0+)?", v))
                        v = shape(v)
                    row[c] = v
                rows.append(row)
            out[table] = rows
        # A run ended at startup ends where the next one starts.
        runs = [
            r for r in self.query(
                f"SELECT CAST({self.q('start')} AS {cast}), CAST({self.q('end')} AS {cast}) FROM recorder_runs ORDER BY run_id"
            )
        ]
        for i, row in enumerate(out["recorder_runs"]):
            nxt = runs[i + 1][0] if i + 1 < len(runs) else None
            end = runs[i][1]
            row["end_vs_next_start"] = None if nxt is None or end is None else ("eq" if end == nxt else "lt" if end < nxt else "gt")
        return out

    def q(self, c: str) -> str:
        return f'"{c}"' if self.dialect == "sqlite" else f"`{c}`"


class SQLite(Backend):
    name = dialect = "sqlite"

    def __init__(self, cfg: str) -> None:
        self.cfg = cfg
        self.path = os.path.join(cfg, DB_FILE)

    def url(self) -> str:
        return f"sqlite:///{self.path}"

    def reset(self) -> None:
        for f in os.listdir(self.cfg):
            if f.startswith(DB_FILE):
                os.remove(os.path.join(self.cfg, f))

    def exec(self, sql: str) -> None:
        with sqlite3.connect(self.path) as conn:
            conn.execute(sql)
        conn.close()

    def query(self, sql: str) -> list[tuple]:
        conn = sqlite3.connect(self.path)
        try:
            return conn.execute(sql).fetchall()
        finally:
            conn.close()

    def schema(self) -> Any:
        conn = sqlite3.connect(self.path)
        try:
            master = [
                list(r)
                for r in conn.execute(
                    "SELECT type, name, tbl_name, sql FROM sqlite_master ORDER BY type, name"
                )
            ]
            pragmas = {
                p: conn.execute(f"PRAGMA {p}").fetchone()[0]
                for p in ("journal_mode", "page_size", "auto_vacuum", "user_version", "application_id", "encoding")
            }
        finally:
            conn.close()
        return {"master": master, "pragmas": pragmas}

    def files(self) -> list[str]:
        return sorted(shape(f) for f in os.listdir(self.cfg) if f.startswith(DB_FILE))


class MariaDB(Backend):
    name = "mariadb"
    dialect = "mysql"

    def __init__(self, server: str) -> None:
        # The venv has pymysql, not mysqlclient (SQLAlchemy's default
        # driver for mysql://); HA supports both.
        server = re.sub(r"^(mysql|mariadb)://", r"\1+pymysql://", server)
        self.server = server.rstrip("/")
        self.engine = create_engine(self.server + "/" + MARIADB_DB + "?charset=utf8mb4")
        self.admin = create_engine(self.server + "/?charset=utf8mb4")

    def url(self) -> str:
        return self.server + "/" + MARIADB_DB + "?charset=utf8mb4"

    def reset(self) -> None:
        self.engine.dispose()
        with self.admin.begin() as c:
            c.execute(text(f"DROP DATABASE IF EXISTS {MARIADB_DB}"))
            c.execute(text(f"CREATE DATABASE {MARIADB_DB} CHARACTER SET utf8mb4 COLLATE utf8mb4_unicode_ci"))

    def exec(self, sql: str) -> None:
        with self.engine.begin() as c:
            c.execute(text(sql))

    def query(self, sql: str) -> list[tuple]:
        with self.engine.connect() as c:
            return [tuple(r) for r in c.execute(text(sql))]

    def schema(self) -> Any:
        tables = sorted(r[0] for r in self.query("SHOW TABLES"))
        out = {}
        for t in tables:
            ddl = self.query(f"SHOW CREATE TABLE `{t}`")[0][1]
            out[t] = re.sub(r" AUTO_INCREMENT=\d+", "", ddl)
        return {"tables": out}

    def version(self) -> str:
        with self.admin.connect() as c:
            return c.execute(text("SELECT VERSION()")).scalar()


async def run_ha(backend: Backend, cfg: str, capture: Capture, ddl: list[str] | None, write: bool = False) -> dict[str, Any]:
    """Start the recorder, let it settle, stop. Returns the notifications.

    With write, a state and an event are recorded too (the cross-open check)."""
    wait_period()

    def on_execute(conn, cursor, statement, parameters, context, executemany):  # noqa: ARG001
        if ddl is not None and statement.lstrip().upper().startswith("CREATE"):
            ddl.append(statement.strip())

    event.listen(Engine, "before_cursor_execute", on_execute)
    try:
        async with async_test_home_assistant(config_dir=cfg) as hass:
            # As bootstrap does before setting up the recorder.
            recorder_helper.async_initialize_recorder(hass)
            await async_setup_component(hass, "persistent_notification", {})
            ok = await async_setup_component(hass, "recorder", {"recorder": {"db_url": backend.url()}})
            await hass.async_block_till_done()
            if ok:
                await get_instance(hass).async_recorder_ready.wait()
                await hass.async_add_executor_job(get_instance(hass).block_till_done)
                if write:
                    hass.states.async_set("sensor.interop", str(time.time()), {"friendly_name": "Interop"})
                    hass.bus.async_fire("hago_interop", {"x": 1})
                    await hass.async_block_till_done()
                    await get_instance(hass).async_block_till_done()
            # Ids not given by the creator are random uuids.
            notes = {
                ("<random>" if re.fullmatch(r"[0-9a-f]{32}", k) else k): {"title": v["title"], "message": v["message"]}
                for k, v in _async_get_or_create_notifications(hass).items()
            }
            await hass.async_stop()
    finally:
        event.remove(Engine, "before_cursor_execute", on_execute)
    return {"setup": ok, "notifications": notes}


def snapshot(backend: Backend) -> dict[str, Any]:
    return {"schema": backend.schema(), "rows": backend.bookkeeping(), "files": backend.files()}


async def scenario(backend: Backend, cfg: str, name: str, ddl: list[str] | None) -> dict[str, Any]:
    capture = Capture()
    capture.replace = [(cfg, "<config>")]
    loggers = [logging.getLogger("homeassistant.components.recorder"), logging.getLogger("homeassistant.setup")]
    backend.reset()
    out: dict[str, Any] = {}

    async def run(step: str, d: list[str] | None = None) -> None:
        capture.lines = []
        for lg in loggers:
            lg.addHandler(capture)
        try:
            res = await run_ha(backend, cfg, capture, d)
        finally:
            for lg in loggers:
                lg.removeHandler(capture)
        out[step] = {**res, "logs": capture.lines, **snapshot(backend)}

    if name == "fresh":
        await run("first", ddl)
    elif name == "reopen":
        await run("first")
        await run("second")
    elif name == "unclean":
        # As after a crash: the last run has no end.
        await run("first")
        backend.exec("UPDATE recorder_runs SET " + backend.q("end") + " = NULL")
        await run("second")
    elif name == "stale":
        # Clean, but longer ago than MAX_RESTART_TIME.
        await run("first")
        old = (dt.datetime.now(dt.UTC) - dt.timedelta(hours=1)).strftime("%Y-%m-%d %H:%M:%S.%f")
        backend.exec(f"UPDATE recorder_runs SET {backend.q('end')} = '{old}', start = '{old}'")
        await run("second")
    elif name == "newer":
        await run("first")
        backend.exec("INSERT INTO schema_changes (schema_version, changed) VALUES (54, '2030-01-01 00:00:00.000000')")
        await run("second")
    elif name == "older":
        # A current schema stamped as an older version. HA migrates it;
        # hago refuses it, so only HA's first run is the reference.
        await run("first")
        backend.exec("UPDATE schema_changes SET schema_version = 52")
        out["stamped"] = snapshot(backend)
    elif name == "corrupt":
        pathlib.Path(backend.path).write_bytes(b"this is not a sqlite database " * 200)
        pathlib.Path(backend.path + "-wal").write_bytes(b"not a wal either")
        await run("first")
    elif name == "empty":
        pathlib.Path(backend.path).write_bytes(b"")
        await run("first")
    else:
        raise ValueError(name)
    return out


SCENARIOS = {
    "sqlite": ["fresh", "reopen", "unclean", "stale", "newer", "older", "corrupt", "empty"],
    "mariadb": ["fresh", "reopen", "unclean", "newer", "older"],
}


async def record(backend_name: str, out_dir: str, schema_dir: str, server: str | None) -> None:
    result: dict[str, Any] = {"scenarios": {}}
    with tempfile.TemporaryDirectory() as cfg:
        backend: Backend = SQLite(cfg) if backend_name == "sqlite" else MariaDB(server or "")
        if isinstance(backend, MariaDB):
            result["server_version"] = backend.version()
        ddl: list[str] = []
        for name in SCENARIOS[backend_name]:
            print(f">> {backend_name} {name}", file=sys.stderr)
            result["scenarios"][name] = await scenario(backend, cfg, name, ddl if name == "fresh" else None)
        result["ddl"] = ddl
    with open(os.path.join(out_dir, backend_name + ".json"), "w") as f:
        json.dump(result, f, indent=1, ensure_ascii=False, sort_keys=True)
        f.write("\n")
    with open(os.path.join(schema_dir, f"schema_{backend.dialect}.sql"), "w") as f:
        f.write(
            f"-- Home Assistant recorder schema as the pinned release creates it ({backend.dialect}).\n"
            "-- Written by tools/golden/run.sh recorder; do not edit.\n"
        )
        for stmt in ddl:
            f.write(f"\n{stmt};\n")


async def open_once(target: str, out: str) -> None:
    backend: Backend = MariaDB(target) if "://" in target else SQLite(target)
    cfg = target if isinstance(backend, SQLite) else tempfile.mkdtemp()
    capture = Capture()
    capture.replace = [(cfg, "<config>")]
    loggers = [logging.getLogger("homeassistant.components.recorder"), logging.getLogger("homeassistant.setup")]
    for lg in loggers:
        lg.addHandler(capture)
    try:
        res = await run_ha(backend, cfg, capture, None, write=True)
    finally:
        for lg in loggers:
            lg.removeHandler(capture)
    with open(out, "w") as f:
        json.dump({**res, "logs": capture.lines, **snapshot(backend)}, f, indent=1, ensure_ascii=False, sort_keys=True)


async def main() -> None:
    if sys.argv[1] == "open":
        await open_once(sys.argv[2], sys.argv[3])
        return
    out_dir, schema_dir = sys.argv[1], sys.argv[2]
    server = sys.argv[3] if len(sys.argv) > 3 else None
    await record("sqlite", out_dir, schema_dir, None)
    if server:
        await record("mariadb", out_dir, schema_dir, server)


if __name__ == "__main__":
    asyncio.run(main())
