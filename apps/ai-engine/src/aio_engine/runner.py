"""Menjalankan satu tugas Go dengan workflow LangGraph.

run_task(task_id) mengklaim tugas di Go (lease), memutuskan mulai/lanjut dari checkpoint,
menjalankan graph dengan heartbeat dan batas waktu, lalu melaporkan hasilnya.

Klaim (Go yang memutuskan, jadi pesan antrean ganda aman):
    start    QUEUED → RUNNING, mulai baru
    recover  RUNNING/IN_REVIEW tanpa pemegang lease aktif → lanjut dari checkpoint
    resume   BLOCKED yang semua langkahnya sudah diputuskan → lanjut dengan keputusan itu
    ditolak  → SKIPPED (tidak ada yang dikerjakan, atau worker lain memegangnya)

Hasil:
    COMPLETED / BLOCKED (menunggu persetujuan) / CANCELLED / FAILED
    RETRY    galat sementara dan percobaan belum habis: lease dilepas, pemanggil (worker)
             menjadwalkan ulang; percobaan berikutnya melanjutkan dari checkpoint
    LOST     lease diambil worker lain (kita dianggap mati): berhenti tanpa melapor
"""

from __future__ import annotations

import asyncio
import logging
import os
import socket
from dataclasses import dataclass, field
from typing import Any, Awaitable, Callable

from langgraph.checkpoint.base import BaseCheckpointSaver
from langgraph.types import Command

from .agents import ALL_ROLES, pick_agent
from .config import Settings
from .errors import is_transient
from .go_client import GoClient, GoError, GoReporter, agent_ids_by_role
from .graph import Deps, build_graph
from .llm import TokenBudget
from .providers import ModelSpec, ProviderFactory
from .reporter import LeaseLost, TaskAborted

log = logging.getLogger("aio_engine.runner")


def default_worker_id() -> str:
    return f"{socket.gethostname()}-{os.getpid()}"


@dataclass
class Outcome:
    task_id: str
    status: str  # COMPLETED | BLOCKED | FAILED | CANCELLED | SKIPPED | RETRY | LOST
    run_id: str | None = None
    result: str = ""
    error: str = ""
    attempt: int = 0
    approvals_needed: list[dict] = field(default_factory=list)
    tokens: int = 0
    models: dict[str, str] = field(default_factory=dict)
    plan: list[dict] = field(default_factory=list)


def build_deps(settings: Settings, factory: ProviderFactory, reporter: Any, agents: list[dict], tokens_used: int) -> Deps:
    specs: dict[str, ModelSpec] = {}
    for key, spec in ALL_ROLES.items():
        a = pick_agent(spec, agents)
        if a:
            specs[key] = ModelSpec(provider=a.get("provider"), model=a.get("model"), runtime=a.get("runtime"))
    stand_in_role = "supervisor" if "supervisor" in specs else next(iter(specs), None)
    stand_in = {k: stand_in_role for k in ALL_ROLES if k not in specs and stand_in_role}
    return Deps(
        settings=settings,
        factory=factory,
        reporter=reporter,
        budget=TokenBudget(settings.task_token_budget, used=tokens_used),
        specs=specs,
        stand_in=stand_in,
    )


def _interrupts(items: Any) -> list[dict]:
    out: list[dict] = []
    for i in items or ():
        out.extend((getattr(i, "value", None) or {}).get("approval_needed", []))
    return out


async def run_task(
    task_id: str,
    *,
    settings: Settings,
    go: GoClient,
    checkpointer: BaseCheckpointSaver,
    factory: ProviderFactory | None = None,
    worker_id: str | None = None,
    on_claimed: Callable[[], Awaitable[None]] | None = None,
) -> Outcome:
    factory = factory or ProviderFactory(settings)
    worker_id = worker_id or settings.worker_id or default_worker_id()
    task = (await go.get_task(task_id))["task"]
    agents = await go.list_agents(task["workspace_id"])
    supervisor = agent_ids_by_role(agents).get("supervisor")

    claim = await go.claim(task_id, worker_id, settings.lease_seconds, supervisor)
    if not claim.claimed:
        log.info("tugas %s dilewati: %s", task_id, claim.reason)
        return Outcome(task_id, "SKIPPED", error=claim.reason)

    if on_claimed:
        await on_claimed()
    task = claim.task
    reporter = GoReporter(go, task_id, agents, claim.run_id, worker_id=worker_id, lease_seconds=settings.lease_seconds)
    config = {"configurable": {"thread_id": f"task:{task_id}"}, "recursion_limit": 200}
    probe = build_graph(build_deps(settings, factory, reporter, agents, 0)).compile(checkpointer=checkpointer)
    snapshot = await probe.aget_state(config)
    fresh = {"task": {"id": task_id, "title": task["title"], "description": task.get("description") or ""}}

    inp: Any
    if claim.mode == "resume":
        inp = Command(resume=claim.decisions or {})
    elif claim.mode == "recover" and snapshot.values and snapshot.next:
        inp = None  # lanjut dari checkpoint terakhir
    else:
        if task["status"] == "IN_REVIEW":
            await reporter.task_status("RUNNING", reason="dimulai ulang tanpa checkpoint")
        inp = fresh

    deps = build_deps(settings, factory, reporter, agents, int(snapshot.values.get("tokens_used", 0) or 0))
    graph = build_graph(deps).compile(checkpointer=checkpointer)
    log.info("tugas %s: %s (percobaan %d, run %s)", task_id, claim.mode, claim.attempt, claim.run_id)
    reporter.start_heartbeat(settings.heartbeat_seconds)
    base = Outcome(task_id, "", reporter.run_id, attempt=claim.attempt)
    try:
        out = await asyncio.wait_for(graph.ainvoke(inp, config), timeout=settings.workflow_timeout_seconds)
    except TaskAborted:
        log.info("tugas %s dihentikan dari luar", task_id)
        await reporter.all_idle()
        return _with(base, "CANCELLED", tokens=deps.budget.used)
    except LeaseLost:
        log.warning("tugas %s: lease diambil worker lain, berhenti", task_id)
        return _with(base, "LOST", tokens=deps.budget.used)
    except Exception as e:  # noqa: BLE001 — setiap kegagalan harus berakhir jelas di Go
        msg = "workflow melewati batas waktu" if isinstance(e, TimeoutError) else f"{type(e).__name__}: {e}"
        await reporter.all_idle()
        if is_transient(e) and claim.attempt < settings.max_attempts:
            log.warning("tugas %s: galat sementara (percobaan %d/%d), diulang: %s", task_id, claim.attempt, settings.max_attempts, msg)
            try:
                await go.release(task_id, worker_id)
            except (GoError, Exception) as e2:  # noqa: BLE001 — lease kedaluwarsa sendiri
                log.warning("lepas lease tugas %s gagal: %s", task_id, e2)
            await reporter.progress(None, f"galat sementara, akan dicoba lagi (percobaan {claim.attempt}/{settings.max_attempts})")
            return _with(base, "RETRY", error=msg, tokens=deps.budget.used)
        if is_transient(e):
            msg = f"gagal setelah {claim.attempt} percobaan: {msg}"
        log.warning("tugas %s gagal: %s", task_id, msg)
        try:
            await go.transition(task_id, "FAILED", error=msg[:5000], run_id=reporter.run_id)
        except (GoError, Exception) as e2:  # noqa: BLE001
            log.warning("tidak bisa menandai tugas %s FAILED: %s", task_id, e2)
        return _with(base, "FAILED", error=msg, tokens=deps.budget.used)
    finally:
        await reporter.stop_heartbeat()

    await reporter.all_idle()
    if out.get("__interrupt__"):
        return _with(base, "BLOCKED", approvals_needed=_interrupts(out["__interrupt__"]), tokens=deps.budget.used, plan=out.get("plan", []))
    return _with(base, "COMPLETED", run_id=reporter.run_id, result=out.get("final", ""), tokens=deps.budget.used,
                 models=out.get("models", {}), plan=out.get("plan", []))


def _with(o: Outcome, status: str, **kw: Any) -> Outcome:
    o.status = status
    for k, v in kw.items():
        setattr(o, k, v)
    return o
