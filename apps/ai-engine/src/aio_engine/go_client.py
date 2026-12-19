"""Klien /internal/v1 Go API dan GoReporter (status tugas + avatar di kantor 3D)."""

from __future__ import annotations

import logging
from typing import Any

import httpx

from .agents import ALL_ROLES, pick_agent
from .reporter import TaskAborted

log = logging.getLogger("aio_engine.go")


class GoError(RuntimeError):
    def __init__(self, status: int, code: str, message: str):
        super().__init__(f"Go API {status} {code}: {message}")
        self.status, self.code, self.message = status, code, message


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

    async def transition(self, task_id: str, status: str, **fields: Any) -> dict:
        body = {"status": status, **{k: v for k, v in fields.items() if v not in (None, "")}}
        return (await self._req("POST", f"/tasks/{task_id}/transition", body))["task"]

    async def set_agent_status(self, agent_id: str, status: str, *, task_id: str | None, peer_id: str | None) -> dict:
        body = {"status": status, "current_task_id": task_id, "peer_agent_id": peer_id}
        return (await self._req("PUT", f"/agents/{agent_id}/status", body))["agent"]


def running_run_id(detail: dict) -> str | None:
    runs = [r for r in detail.get("runs", []) if r.get("status") == "RUNNING"]
    return runs[-1]["id"] if runs else None


def latest_run_id(detail: dict) -> str | None:
    runs = detail.get("runs") or []
    return max(runs, key=lambda r: r.get("started_at", ""))["id"] if runs else None


class GoReporter:
    """Reporter yang menulis ke Go. Status avatar bersifat visual: kegagalannya dicatat, tidak
    menggagalkan workflow. Status TUGAS wajib berhasil, kecuali tugas sudah dibatalkan."""

    def __init__(self, go: GoClient, task_id: str, agents: list[dict], run_id: str | None):
        self.go, self.task_id, self.run_id = go, task_id, run_id
        self.agent_ids: dict[str, str] = {}
        for key, spec in ALL_ROLES.items():
            a = pick_agent(spec, agents)
            if a:
                self.agent_ids[key] = a["id"]
        self.touched: set[str] = set()

    async def ensure_active(self) -> None:
        t = (await self.go.get_task(self.task_id))["task"]
        if t["status"] == "CANCELLED":
            raise TaskAborted("tugas dibatalkan dari luar")

    async def task_status(self, status: str, *, summary: str = "", reason: str = "", error: str = "", result: str = "") -> None:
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
            # Sudah di status itu (mis. node diulang setelah checkpoint): bukan kesalahan.
        if status == "RUNNING":
            self.run_id = running_run_id(await self.go.get_task(self.task_id)) or self.run_id

    async def agent_status(self, role_key: str, status: str, *, peer_role: str | None = None) -> None:
        agent = self.agent_ids.get(role_key)
        if not agent:
            return
        peer = self.agent_ids.get(peer_role) if peer_role else None
        if status == "COMMUNICATING" and (not peer or peer == agent):
            status, peer = "WORKING", None
        idle = status in ("IDLE",)
        try:
            await self.go.set_agent_status(agent, status, task_id=None if idle else self.task_id, peer_id=peer)
            self.touched.add(role_key)
        except (GoError, httpx.HTTPError) as e:
            log.warning("status agent %s → %s gagal: %s", role_key, status, e)

    async def agent_idle(self, role_key: str) -> None:
        await self.agent_status(role_key, "IDLE")

    async def all_idle(self) -> None:
        for role in sorted(self.touched):
            await self.agent_idle(role)
