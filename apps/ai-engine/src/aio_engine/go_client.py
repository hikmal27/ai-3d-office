"""Klien /internal/v1 Go API dan GoReporter (status tugas, avatar, kemajuan, persetujuan)."""

from __future__ import annotations

import asyncio
import logging
from dataclasses import dataclass, field
from typing import Any

import httpx

from .agents import ALL_ROLES, pick_agent
from .reporter import LeaseLost, TaskAborted

log = logging.getLogger("aio_engine.go")


class GoError(RuntimeError):
    def __init__(self, status: int, code: str, message: str):
        super().__init__(f"Go API {status} {code}: {message}")
        self.status, self.code, self.message = status, code, message


@dataclass
class Claim:
    claimed: bool
    reason: str = ""
    mode: str = ""  # start | recover | resume
    task: dict = field(default_factory=dict)
    run_id: str | None = None
    attempt: int = 0
    decisions: dict[str, bool] | None = None


class GoClient:
    def __init__(self, base_url: str, token: str, *, transport: httpx.AsyncBaseTransport | None = None, timeout: float = 15):
        if not token:
            raise RuntimeError("INTERNAL_SERVICE_TOKEN kosong: isi di apps/ai-engine/.env (sama dengan apps/api/.env)")
        self._http = httpx.AsyncClient(
            base_url=base_url.rstrip("/") + "/internal/v1",
            headers={"Authorization": f"Bearer {token}", "Content-Type": "application/json"},
            timeout=timeout,
            transport=transport,
        )

    async def aclose(self) -> None:
        await self._http.aclose()

    async def _req(self, method: str, path: str, body: dict | None = None) -> dict:
        r = await self._http.request(method, path, json=body)
        try:
            data = r.json()
        except ValueError:
            data = {}
        if r.status_code >= 400:
            err = data.get("error") or {}
            raise GoError(r.status_code, err.get("code", "unknown"), err.get("message", r.text[:200]))
        return data

    async def get_task(self, task_id: str) -> dict:
        return await self._req("GET", f"/tasks/{task_id}")

    async def list_agents(self, workspace_id: str) -> list[dict]:
        return (await self._req("GET", f"/workspaces/{workspace_id}/agents"))["agents"]

    async def claim(self, task_id: str, worker_id: str, lease_seconds: int, assignee_agent_id: str | None) -> Claim:
        d = await self._req("POST", f"/tasks/{task_id}/claim", {
            "worker_id": worker_id, "lease_seconds": lease_seconds, "assignee_agent_id": assignee_agent_id,
        })
        return Claim(
            claimed=bool(d.get("claimed")), reason=d.get("reason", ""), mode=d.get("mode", ""),
            task=d.get("task") or {}, run_id=d.get("run_id"), attempt=int(d.get("attempt") or 0),
            decisions=d.get("decisions"),
        )

    async def heartbeat(self, task_id: str, worker_id: str, lease_seconds: int) -> dict:
        return await self._req("POST", f"/tasks/{task_id}/heartbeat", {"worker_id": worker_id, "lease_seconds": lease_seconds})

    async def release(self, task_id: str, worker_id: str) -> None:
        await self._req("POST", f"/tasks/{task_id}/release", {"worker_id": worker_id})

    async def transition(self, task_id: str, status: str, **fields: Any) -> dict:
        body = {"status": status, **{k: v for k, v in fields.items() if v not in (None, "")}}
        return (await self._req("POST", f"/tasks/{task_id}/transition", body))["task"]

    async def progress(self, task_id: str, percent: int | None, message: str, agent_id: str | None) -> None:
        await self._req("POST", f"/tasks/{task_id}/progress", {"percent": percent, "message": message[:500], "agent_id": agent_id})

    async def request_approval(self, task_id: str, steps: list[dict], reason: str, run_id: str | None) -> list[dict]:
        d = await self._req("POST", f"/tasks/{task_id}/approval-requests", {"steps": steps, "reason": reason, "run_id": run_id})
        return d["approval_requests"]

    async def save_artifact(self, task_id: str, *, kind: str, name: str, content: str, mime_type: str, run_id: str | None) -> dict:
        d = await self._req("POST", f"/tasks/{task_id}/artifacts", {
            "kind": kind, "name": name, "content": content, "mime_type": mime_type, "run_id": run_id,
        })
        return d["artifact"]

    async def post_message(self, agent_id: str, task_id: str, content: str, to_agent_id: str | None) -> None:
        await self._req("POST", f"/agents/{agent_id}/messages", {"task_id": task_id, "content": content[:4000], "to_agent_id": to_agent_id})

    async def set_agent_status(self, agent_id: str, status: str, *, task_id: str | None, peer_id: str | None) -> dict:
        body = {"status": status, "current_task_id": task_id, "peer_agent_id": peer_id}
        return (await self._req("PUT", f"/agents/{agent_id}/status", body))["agent"]


def agent_ids_by_role(agents: list[dict]) -> dict[str, str]:
    out: dict[str, str] = {}
    for key, spec in ALL_ROLES.items():
        a = pick_agent(spec, agents)
        if a:
            out[key] = a["id"]
    return out


class GoReporter:
    """Reporter yang menulis ke Go, dengan heartbeat lease di latar belakang.

    Heartbeat memperpanjang lease dan membawa sinyal berhenti; ensure_active() (dipanggil di
    setiap node dan sebelum setiap panggilan model) menaikkan TaskAborted/LeaseLost.
    """

    def __init__(self, go: GoClient, task_id: str, agents: list[dict], run_id: str | None, *, worker_id: str = "", lease_seconds: int = 60):
        self.go, self.task_id, self.run_id = go, task_id, run_id
        self.worker_id, self.lease_seconds = worker_id, lease_seconds
        self.agent_ids = agent_ids_by_role(agents)
        self.touched: set[str] = set()
        self._stop: BaseException | None = None
        self._hb: asyncio.Task | None = None

    # ------------------------------------------------------------ heartbeat --

    async def beat(self) -> None:
        hb = await self.go.heartbeat(self.task_id, self.worker_id, self.lease_seconds)
        if hb.get("cancel"):
            self._stop = TaskAborted(f"tugas berhenti dari luar ({hb.get('status')})")
        elif not hb.get("lease_ok"):
            self._stop = LeaseLost("lease diambil worker lain")

    def start_heartbeat(self, interval: float) -> None:
        async def loop() -> None:
            while True:
                await asyncio.sleep(interval)
                try:
                    await self.beat()
                except (GoError, httpx.HTTPError) as e:
                    # Go sementara tidak terjangkau: lease belum tentu hilang, coba lagi.
                    log.warning("heartbeat tugas %s gagal: %s", self.task_id, e)

        self._hb = asyncio.create_task(loop())

    async def stop_heartbeat(self) -> None:
        if self._hb:
            self._hb.cancel()
            try:
                await self._hb
            except asyncio.CancelledError:
                pass

    async def ensure_active(self) -> None:
        if self._stop is not None:
            raise self._stop

    # --------------------------------------------------------------- tugas --

    async def task_status(self, status: str, *, summary: str = "", reason: str = "", error: str = "", result: str = "") -> None:
        await self.ensure_active()
        try:
            await self.go.transition(
                self.task_id, status, summary=summary, reason=reason, error=error, result=result,
                run_id=self.run_id if status != "RUNNING" else None,
            )
        except GoError as e:
            if e.status != 409:
                raise
            current = (await self.go.get_task(self.task_id))["task"]["status"]
            if current == "CANCELLED":
                raise TaskAborted("tugas dibatalkan dari luar") from e
            if current != status:
                raise
            # Sudah di status itu (node diulang setelah checkpoint): bukan kesalahan.
        if status == "RUNNING":
            detail = await self.go.get_task(self.task_id)
            running = [r for r in detail.get("runs", []) if r.get("status") == "RUNNING"]
            if running:
                self.run_id = running[-1]["id"]

    async def request_approval(self, steps: list[dict], reason: str) -> None:
        await self.ensure_active()
        body = [{"key": s["key"], "title": s["title"][:200], "agent_id": self.agent_ids.get(s.get("role", ""))} for s in steps]
        await self.go.request_approval(self.task_id, body, reason, self.run_id)

    # ------------------------------------------------------- informatif saja --

    async def _soft(self, what: str, coro) -> None:
        try:
            await coro
        except (GoError, httpx.HTTPError) as e:
            log.warning("%s (tugas %s) gagal: %s", what, self.task_id, e)

    async def progress(self, percent: int | None, message: str, *, role_key: str | None = None) -> None:
        await self._soft("progress", self.go.progress(self.task_id, percent, message, self.agent_ids.get(role_key or "")))

    async def artifact(self, kind: str, name: str, content: str, mime_type: str = "text/markdown") -> None:
        if content.strip():
            await self._soft("artifact", self.go.save_artifact(
                self.task_id, kind=kind, name=name, content=content[:200_000], mime_type=mime_type, run_id=self.run_id))

    async def message(self, from_role: str, to_role: str | None, content: str) -> None:
        sender = self.agent_ids.get(from_role) or self.agent_ids.get("supervisor")
        to = self.agent_ids.get(to_role or "")
        if sender:
            await self._soft("pesan agent", self.go.post_message(sender, self.task_id, content, to if to != sender else None))

    async def agent_status(self, role_key: str, status: str, *, peer_role: str | None = None) -> None:
        agent = self.agent_ids.get(role_key)
        if not agent:
            return
        peer = self.agent_ids.get(peer_role) if peer_role else None
        if status == "COMMUNICATING" and (not peer or peer == agent):
            status, peer = "WORKING", None
        await self._soft(f"status agent {role_key} → {status}", self.go.set_agent_status(
            agent, status, task_id=None if status == "IDLE" else self.task_id, peer_id=peer))
        self.touched.add(role_key)

    async def agent_idle(self, role_key: str) -> None:
        await self.agent_status(role_key, "IDLE")

    async def all_idle(self) -> None:
        for role in sorted(self.touched):
            await self.agent_idle(role)
