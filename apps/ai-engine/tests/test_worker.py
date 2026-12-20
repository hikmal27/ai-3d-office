"""Worker terhadap Redis sungguhan (stream unik per tes, dihapus setelahnya).

Berjalan bila TEST_REDIS_URL diisi, mis. redis://127.0.0.1:6379/15.
"""

from __future__ import annotations

import asyncio
import os
import uuid

import pytest
from langgraph.checkpoint.memory import InMemorySaver

from aio_engine.go_client import GoClient
from aio_engine.worker import Worker

pytestmark = pytest.mark.skipif(not os.environ.get("TEST_REDIS_URL"), reason="TEST_REDIS_URL kosong")


class RateLimitError(Exception):
    pass


@pytest.fixture
async def redis_client():
    import redis.asyncio as redis

    r = redis.from_url(os.environ["TEST_REDIS_URL"], decode_responses=True)
    keys: list[str] = []
    yield r, keys
    if keys:
        await r.delete(*keys)
    await r.aclose()


def make_worker(settings, fake_go, factory, r, keys, worker_id="w1", **over):
    tag = keys[0].split(":")[-1] if keys else uuid.uuid4().hex[:8]
    if not keys:
        keys += [f"aio:test:tasks:{tag}", f"aio:test:dead:{tag}"]
    s = settings.model_copy(update={
        "queue_stream": keys[0], "dead_letter_stream": keys[1], "queue_group": "g",
        "worker_id": worker_id, "retry_backoff_seconds": 0, "reclaim_idle_seconds": 0.05, **over,
    })
    go = GoClient("http://go.test", "t" * 40, transport=fake_go.transport())
    return Worker(s, go, InMemorySaver(), r, factory=factory)


async def publish(r, stream, task_id):
    return await r.xadd(stream, {"task_id": task_id, "workspace_id": "ws", "kind": "queued"})


async def pump(w: Worker, rounds: int = 20) -> None:
    """Putaran worker tanpa loop tak berujung: ambil alih, baca, tunggu yang berjalan."""
    for _ in range(rounds):
        await w.reclaim()
        got = await w.poll(block_ms=50)
        await w.drain()
        if not got and not w.inflight:
            pending = await w.r.xpending(w.stream, w.group)
            if not pending["pending"]:
                return
            await asyncio.sleep(0.06)


async def test_end_to_end_dan_ack(settings, fake_go, fake_factory, redis_client):
    r, keys = redis_client
    w = make_worker(settings, fake_go, fake_factory(), r, keys)
    await w.ensure_group(from_start=False)
    tid = fake_go.add_task()
    await publish(r, w.stream, tid)
    await pump(w)
    assert [o.status for o in w.outcomes] == ["COMPLETED"]
    assert fake_go.tasks[tid]["status"] == "COMPLETED"
    assert (await r.xpending(w.stream, w.group))["pending"] == 0


async def test_pesan_ganda_dikerjakan_sekali(settings, fake_go, fake_factory, script, redis_client):
    r, keys = redis_client
    w = make_worker(settings, fake_go, fake_factory(delay=0.02), r, keys)
    await w.ensure_group(from_start=False)
    tid = fake_go.add_task()
    for _ in range(3):
        await publish(r, w.stream, tid)
    await pump(w)
    # Satu dikerjakan; sisanya ditolak (klaim Go atau penjaga lokal worker) dan di-ACK.
    assert [o.status for o in w.outcomes].count("COMPLETED") == 1
    assert all(o.status == "SKIPPED" for o in w.outcomes if o.status != "COMPLETED")
    assert script.calls.count("plan") == 1 and len(fake_go.runs[tid]) == 1
    assert (await r.xpending(w.stream, w.group))["pending"] == 0


async def test_galat_sementara_dijadwalkan_ulang(settings, fake_go, script, redis_client):
    from test_workflow import fake_factory_with

    failed = {"n": 0}

    def flaky(messages):
        text = script(messages)
        if script.calls[-1] == "s1" and not failed["n"]:
            failed["n"] += 1
            raise RateLimitError("429")
        return text

    r, keys = redis_client
    w = make_worker(settings, fake_go, fake_factory_with(settings, flaky), r, keys)
    await w.ensure_group(from_start=False)
    tid = fake_go.add_task()
    await publish(r, w.stream, tid)
    await pump(w)
    assert [o.status for o in w.outcomes] == ["RETRY", "COMPLETED"]
    assert fake_go.tasks[tid]["attempts"] == 2
    entries = await r.xrange(w.stream)
    assert [e[1]["kind"] for e in entries] == ["queued", "retry"]


async def test_percobaan_habis_masuk_dead_letter(settings, fake_go, script, redis_client):
    from test_workflow import fake_factory_with

    def down(messages):
        text = script(messages)
        if script.calls[-1] != "plan":
            raise RateLimitError("429")
        return text

    r, keys = redis_client
    w = make_worker(settings, fake_go, fake_factory_with(settings, down), r, keys, max_attempts=2)
    await w.ensure_group(from_start=False)
    tid = fake_go.add_task()
    await publish(r, w.stream, tid)
    await pump(w)
    assert [o.status for o in w.outcomes] == ["RETRY", "FAILED"]
    assert fake_go.tasks[tid]["status"] == "FAILED"
    dead = await r.xrange(w.s.dead_letter_stream)
    assert len(dead) == 1 and dead[0][1]["task_id"] == tid and dead[0][1]["reason"].startswith("gagal setelah 2 percobaan")


async def test_pesan_worker_mati_diambil_alih(settings, fake_go, fake_factory, redis_client):
    """Worker A menerima pesan lalu mati sebelum klaim; worker B mengambil alih (XAUTOCLAIM)."""
    r, keys = redis_client
    b = make_worker(settings, fake_go, fake_factory(), r, keys, worker_id="b")
    await b.ensure_group(from_start=False)
    tid = fake_go.add_task()
    await publish(r, b.stream, tid)
    got = await r.xreadgroup("g", "a-mati", {b.stream: ">"}, count=1)  # A membaca, lalu mati
    assert got and (await r.xpending(b.stream, "g"))["pending"] == 1
    await asyncio.sleep(0.1)
    await pump(b)
    assert [o.status for o in b.outcomes] == ["COMPLETED"]
    assert (await r.xpending(b.stream, "g"))["pending"] == 0


async def test_go_mati_pesan_tetap_pending_lalu_dead_letter(settings, fake_go, fake_factory, redis_client):
    r, keys = redis_client
    w = make_worker(settings, fake_go, fake_factory(), r, keys, max_deliveries=2)
    await w.ensure_group(from_start=False)
    tid = fake_go.add_task()
    await publish(r, w.stream, tid)
    fake_go.down = True
    await w.poll(block_ms=50)
    await w.drain()
    assert (await r.xpending(w.stream, w.group))["pending"] == 1  # tidak di-ACK
    for _ in range(3):
        await asyncio.sleep(0.06)
        await w.reclaim()
        await w.drain()
    dead = await r.xrange(w.s.dead_letter_stream)
    assert len(dead) == 1 and "tanpa berhasil diklaim" in dead[0][1]["reason"]
    assert (await r.xpending(w.stream, w.group))["pending"] == 0
    assert fake_go.tasks[tid]["status"] == "QUEUED"  # Go tetap sumber kebenaran; reconciler menyusul
