"""Checkpointer LangGraph: PostgreSQL bila DATABASE_URL diisi, selain itu di memori.

Tabel checkpoint dipisah ke schema sendiri (default `langgraph`) supaya tidak bercampur dengan
tabel milik Go (migration Go tidak mengenalnya). Pesan galat tidak pernah memuat URL database:
URL berisi kata sandi.
"""

from __future__ import annotations

import re
from contextlib import asynccontextmanager
from typing import AsyncIterator

from langgraph.checkpoint.base import BaseCheckpointSaver
from langgraph.checkpoint.memory import InMemorySaver

_IDENT = re.compile(r"^[a-z_][a-z0-9_]{0,62}$")


class CheckpointError(RuntimeError):
    pass


@asynccontextmanager
async def open_checkpointer(database_url: str, schema: str = "langgraph") -> AsyncIterator[BaseCheckpointSaver]:
    if not database_url:
        yield InMemorySaver()
        return
    if not _IDENT.match(schema):
        raise CheckpointError(f"nama schema checkpoint tidak valid: {schema!r}")

    import psycopg
    from psycopg.conninfo import make_conninfo
    from psycopg.rows import dict_row
    from langgraph.checkpoint.postgres.aio import AsyncPostgresSaver

    try:
        conninfo = make_conninfo(database_url, options=f"-c search_path={schema}")
    except Exception:
        raise CheckpointError("DATABASE_URL tidak bisa dibaca (periksa formatnya; isinya sengaja tidak ditampilkan)") from None
    try:
        conn = await psycopg.AsyncConnection.connect(conninfo, autocommit=True, prepare_threshold=0, row_factory=dict_row)
    except psycopg.OperationalError as e:
        # Pesan psycopg bisa memuat host; jangan sertakan kredensial.
        raise CheckpointError(f"tidak bisa terhubung ke PostgreSQL untuk checkpoint ({type(e).__name__})") from None
    try:
        await conn.execute(f'CREATE SCHEMA IF NOT EXISTS "{schema}"')
        saver = AsyncPostgresSaver(conn)
        await saver.setup()
        yield saver
    finally:
        await conn.close()
