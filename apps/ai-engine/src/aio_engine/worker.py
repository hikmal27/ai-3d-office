"""Worker: membaca tugas dari Redis Stream yang dipublish Go (consumer group).

Semantik (database Go adalah sumber kebenaran, pesan hanya pemicu):

1. Baca pesan (XREADGROUP). Klaim tugas di Go.
   - Klaim ditolak (sudah selesai, dipegang worker lain, menunggu persetujuan) → ACK.
   - Klaim berhasil → ACK, lalu kerjakan. Sejak klaim, pemulihan dijamin Go: lease yang
     kedaluwarsa (worker mati) dikirim ulang oleh reconciler Go dan diklaim worker lain,
     yang melanjutkan dari checkpoint.
   - Go tidak terjangkau saat klaim → TIDAK di-ACK. Pesan tetap pending.
2. Pesan pending yang diam lebih dari RECLAIM_IDLE_SECONDS (worker mati sebelum klaim, atau
   klaim gagal) diambil alih dengan XAUTOCLAIM. Setelah MAX_DELIVERIES pengiriman, pesan
   dipindah ke dead-letter stream dan di-ACK.
3. Galat sementara di tengah workflow (runner → RETRY): tunggu RETRY_BACKOFF_SECONDS ×
   percobaan, lalu kirim pesan baru ke stream. Percobaan habis → tugas FAILED dan dicatat di
   dead-letter stream supaya bisa ditelusuri.
"""

from __future__ import annotations

import asyncio
import logging
import time

from langgraph.checkpoint.base import BaseCheckpointSaver

from .config import Settings
from .go_client import GoClient
from .providers import ProviderFactory
from .runner import Outcome, default_worker_id, run_task

log = logging.getLogger("aio_engine.worker")


class Worker:
    def __init__(self, settings: Settings, go: GoClient, checkpointer: BaseCheckpointSaver, redis, *, factory: ProviderFactory | None = None):
        self.s, self.go, self.cp, self.r = settings, go, checkpointer, redis
        self.factory = factory or ProviderFactory(settings)
        self.worker_id = settings.worker_id or default_worker_id()
        self.consumer = self.worker_id
        self.stream, self.group = settings.queue_stream, settings.queue_group
        self.sem = asyncio.Semaphore(settings.worker_concurrency)
        self.inflight: set[asyncio.Task] = set()
        self.running: set[str] = set()  # tugas yang sedang dikerjakan proses ini
        self.outcomes: list[Outcome] = []  # untuk tes dan log

    async def ensure_group(self, from_start: bool) -> None:
        from redis.exceptions import ResponseError

        try:
            await self.r.xgroup_create(self.stream, self.group, id="0" if from_start else "$", mkstream=True)
            log.info("consumer group %s dibuat di %s (%s)", self.group, self.stream, "dari awal" if from_start else "pesan baru saja")
        except ResponseError as e:
            if "BUSYGROUP" not in str(e):
                raise

    # ---------------------------------------------------------------- pesan --

    async def dead_letter(self, msg_id: str, fields: dict, reason: str, attempts: int | None = None) -> None:
        await self.r.xadd(self.s.dead_letter_stream, {
            "task_id": fields.get("task_id", ""), "workspace_id": fields.get("workspace_id", ""),
            "source_id": msg_id, "reason": reason[:2000], "attempts": str(attempts or ""),
            "worker_id": self.worker_id, "at": str(int(time.time())),
        }, maxlen=100_000, approximate=True)
        log.warning("tugas %s masuk dead-letter: %s", fields.get("task_id"), reason)

    async def handle(self, msg_id: str, fields: dict) -> None:
        task_id = fields.get("task_id", "")
        if not task_id:
            await self.dead_letter(msg_id, fields, "pesan tanpa task_id")
            await self.r.xack(self.stream, self.group, msg_id)
            return
        if task_id in self.running:
            # Pesan ganda untuk tugas yang sedang kita kerjakan: cukup ACK.
            await self.r.xack(self.stream, self.group, msg_id)
            return
        self.running.add(task_id)
        try:
            await self._handle(msg_id, fields, task_id)
        finally:
            self.running.discard(task_id)

    async def _handle(self, msg_id: str, fields: dict, task_id: str) -> None:
        acked = False

        async def ack() -> None:
            nonlocal acked
            if not acked:
                acked = True
                await self.r.xack(self.stream, self.group, msg_id)

        try:
            out = await run_task(task_id, settings=self.s, go=self.go, checkpointer=self.cp, factory=self.factory,
                                 worker_id=self.worker_id, on_claimed=ack)
        except Exception as e:  # noqa: BLE001 — galat sebelum/di luar workflow (mis. Go mati)
            if acked:
                log.exception("tugas %s: galat setelah klaim; reconciler Go akan mengirim ulang", task_id)
            else:
                log.warning("tugas %s: belum bisa diklaim (%s); pesan tetap pending", task_id, e)
            return
        self.outcomes.append(out)
        log.info("tugas %s → %s (percobaan %d, run %s, ±%d token)%s", task_id, out.status, out.attempt, out.run_id, out.tokens,
                 f": {out.error}" if out.error else "")
        await ack()  # klaim ditolak (SKIPPED) juga selesai di sini
        if out.status == "RETRY":
            await asyncio.sleep(self.s.retry_backoff_seconds * max(1, out.attempt))
            await self.r.xadd(self.stream, {"task_id": task_id, "workspace_id": fields.get("workspace_id", ""), "kind": "retry",
                                            "attempt": str(out.attempt + 1)})
        elif out.status == "FAILED" and out.error.startswith("gagal setelah"):
            await self.dead_letter(msg_id, fields, out.error, out.attempt)

    def dispatch(self, msg_id: str, fields: dict) -> None:
        async def run() -> None:
            try:
                await self.handle(msg_id, fields)
            finally:
                self.sem.release()

        t = asyncio.create_task(run())
        self.inflight.add(t)
        t.add_done_callback(self.inflight.discard)

    def free_slots(self) -> int:
        return self.sem._value  # noqa: SLF001 — jumlah slot kosong, hanya dibaca

    async def reclaim(self) -> int:
        """Ambil alih pesan pending yang terlalu lama diam (milik worker mana pun)."""
        n = self.free_slots()
        if n <= 0:
            return 0
        _, entries, *_ = await self.r.xautoclaim(self.stream, self.group, self.consumer,
                                                 min_idle_time=int(self.s.reclaim_idle_seconds * 1000), start_id="0-0", count=n)
        taken = 0
        for msg_id, fields in entries:
            if fields is None:  # pesan sudah dihapus dari stream
                await self.r.xack(self.stream, self.group, msg_id)
                continue
            info = await self.r.xpending_range(self.stream, self.group, min=msg_id, max=msg_id, count=1)
            deliveries = info[0]["times_delivered"] if info else 1
            if deliveries > self.s.max_deliveries:
                await self.dead_letter(msg_id, fields, f"pesan dikirim {deliveries} kali tanpa berhasil diklaim", deliveries)
                await self.r.xack(self.stream, self.group, msg_id)
                continue
            log.info("mengambil alih pesan %s (tugas %s, pengiriman ke-%d)", msg_id, fields.get("task_id"), deliveries)
            await self.sem.acquire()
            self.dispatch(msg_id, fields)
            taken += 1
        return taken

    async def poll(self, block_ms: int = 2000) -> int:
        n = self.free_slots()
        if n <= 0:
            await asyncio.sleep(0.2)
            return 0
        resp = await self.r.xreadgroup(self.group, self.consumer, {self.stream: ">"}, count=n, block=block_ms)
        entries = resp[0][1] if resp else []
        for msg_id, fields in entries:
            await self.sem.acquire()
            self.dispatch(msg_id, fields)
        return len(entries)

    async def run(self, stop: asyncio.Event, *, from_start: bool = False) -> None:
        await self.ensure_group(from_start)
        log.info("worker %s siap (konkurensi %d, lease %ds, maks. %d percobaan)",
                 self.worker_id, self.s.worker_concurrency, self.s.lease_seconds, self.s.max_attempts)
        last_reclaim = 0.0
        try:
            while not stop.is_set():
                if time.monotonic() - last_reclaim >= min(self.s.reclaim_idle_seconds, 30):
                    last_reclaim = time.monotonic()
                    await self.reclaim()
                await self.poll()
        finally:
            await self.drain()

    async def drain(self) -> None:
        if self.inflight:
            log.info("menunggu %d tugas yang sedang berjalan", len(self.inflight))
            await asyncio.gather(*self.inflight, return_exceptions=True)


async def run_worker(settings: Settings, go: GoClient, checkpointer: BaseCheckpointSaver, stop: asyncio.Event, *, from_start: bool = False) -> None:
    import redis.asyncio as redis

    r = redis.from_url(settings.redis_url, decode_responses=True)
    try:
        await Worker(settings, go, checkpointer, r).run(stop, from_start=from_start)
    finally:
        await r.aclose()
