"""Worker sederhana: membaca tugas QUEUED dari Redis Stream yang dipublish Go.

Ini versi minimum Phase 3 supaya tombol "Jalankan" di kantor 3D langsung dikerjakan.
Phase 4 menambah retry, dead-letter, pengambilalihan pesan dari worker mati (XAUTOCLAIM),
dan streaming event. Database Go tetap sumber kebenaran: pesan hanya pemicu, run_task membaca
status tugas sendiri dan melewati tugas yang sudah tidak QUEUED.
"""

from __future__ import annotations

import asyncio
import logging
import os
import socket

from langgraph.checkpoint.base import BaseCheckpointSaver

from .config import Settings
from .go_client import GoClient
from .providers import ProviderFactory
from .runner import run_task

log = logging.getLogger("aio_engine.worker")


async def run_worker(settings: Settings, go: GoClient, checkpointer: BaseCheckpointSaver, stop: asyncio.Event, *, from_start: bool = False) -> None:
    import redis.asyncio as redis
    from redis.exceptions import ResponseError

    r = redis.from_url(settings.redis_url, decode_responses=True)
    stream, group = settings.queue_stream, settings.queue_group
    consumer = f"{socket.gethostname()}-{os.getpid()}"
    try:
        await r.xgroup_create(stream, group, id="0" if from_start else "$", mkstream=True)
        log.info("consumer group %s dibuat di %s (%s)", group, stream, "dari awal" if from_start else "pesan baru saja")
    except ResponseError as e:
        if "BUSYGROUP" not in str(e):
            raise
    factory = ProviderFactory(settings)
    sem = asyncio.Semaphore(settings.worker_concurrency)
    inflight: set[asyncio.Task] = set()

    async def handle(msg_id: str, fields: dict) -> None:
        task_id = fields.get("task_id", "")
        try:
            out = await run_task(task_id, settings=settings, go=go, checkpointer=checkpointer, factory=factory)
            log.info("tugas %s → %s (run %s, ±%d token)", task_id, out.status, out.run_id, out.tokens)
        except Exception:  # noqa: BLE001
            log.exception("tugas %s: galat di luar workflow", task_id)
        finally:
            await r.xack(stream, group, msg_id)
            sem.release()

    log.info("worker %s siap (konkurensi %d)", consumer, settings.worker_concurrency)
    cursor = "0"  # pesan milik consumer ini yang belum di-ACK dulu, lalu yang baru
    try:
        while not stop.is_set():
            resp = await r.xreadgroup(group, consumer, {stream: cursor}, count=settings.worker_concurrency, block=2000)
            entries = resp[0][1] if resp else []
            if cursor == "0" and not entries:
                cursor = ">"
                continue
            for msg_id, fields in entries:
                await sem.acquire()
                t = asyncio.create_task(handle(msg_id, fields))
                inflight.add(t)
                t.add_done_callback(inflight.discard)
    finally:
        if inflight:
            log.info("menunggu %d tugas yang sedang berjalan", len(inflight))
            await asyncio.gather(*inflight, return_exceptions=True)
        await r.aclose()
