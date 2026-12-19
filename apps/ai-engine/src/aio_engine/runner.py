"""Menjalankan satu tugas Go dengan workflow LangGraph.

    run_task(task_id) membaca tugas dari Go, memutuskan mulai/lanjut dari checkpoint, menjalankan
    graph dengan batas waktu, lalu melaporkan hasil akhir (COMPLETED + result, atau FAILED +
    error) beserta run_id Go.

Status tugas saat dipanggil:
    QUEUED                → RUNNING (supervisor jadi penanggung jawab bila kosong), mulai baru
    RUNNING / IN_REVIEW   → lanjut dari checkpoint (proses sebelumnya berhenti di tengah);
                            tanpa checkpoint: mulai ulang
    BLOCKED               → menunggu persetujuan; dengan keputusan: RUNNING lalu dilanjutkan
    lainnya               → dilewati (tidak ada yang perlu dikerjakan)
"""

from __future__ import annotations

import asyncio
import logging
from dataclasses import dataclass, field
from typing import Any

from langgraph.checkpoint.base import BaseCheckpointSaver
from langgraph.types import Command

from .agents import ALL_ROLES, pick_agent
from .config import Settings
from .go_client import GoClient, GoError, GoReporter, latest_run_id, running_run_id
from .graph import Deps, build_graph
from .llm import TokenBudget
from .providers import ModelSpec, ProviderFactory
from .reporter import TaskAborted

log = logging.getLogger("aio_engine.runner")


@dataclass
class Outcome:
    task_id: str
    status: str  # COMPLETED | BLOCKED | FAILED | CANCELLED | SKIPPED
    run_id: str | None = None
    result: str = ""
    error: str = ""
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


def _interrupts(snapshot: Any) -> list[dict]:
    out: list[dict] = []
    for t in getattr(snapshot, "tasks", ()) or ():
        for i in getattr(t, "interrupts", ()) or ():
            out.extend((i.value or {}).get("approval_needed", []))
    return out


async def run_task(
    task_id: str,
    *,
    settings: Settings,
    go: GoClient,
    checkpointer: BaseCheckpointSaver,
    factory: ProviderFactory | None = None,
    decision: dict[str, bool] | None = None,
) -> Outcome:
    factory = factory or ProviderFactory(settings)
    detail = await go.get_task(task_id)
    task = detail["task"]
    agents = await go.list_agents(task["workspace_id"])
    reporter = GoReporter(go, task_id, agents, run_id=running_run_id(detail) or latest_run_id(detail))
    config = {"configurable": {"thread_id": f"task:{task_id}"}, "recursion_limit": 200}

    probe = build_graph(build_deps(settings, factory, reporter, agents, 0)).compile(checkpointer=checkpointer)
    snapshot = await probe.aget_state(config)
    has_checkpoint = bool(snapshot.values)
    pending = _interrupts(snapshot)
    status = task["status"]
    fresh = {"task": {"id": task_id, "title": task["title"], "description": task.get("description") or ""}}

    async def to_running() -> None:
        assignee = None if task.get("assignee_agent_id") else reporter.agent_ids.get("supervisor")
        try:
            await go.transition(task_id, "RUNNING", assignee_agent_id=assignee, reason="dikerjakan AI Engine")
        except GoError as e:
            if e.status != 409:
                raise
        reporter.run_id = running_run_id(await go.get_task(task_id)) or reporter.run_id

    inp: Any
    if status == "QUEUED":
        await to_running()
        inp = fresh
    elif status in ("RUNNING", "IN_REVIEW"):
        if has_checkpoint and snapshot.next and not pending:
            inp = None  # lanjut dari checkpoint terakhir
        else:
            if status == "IN_REVIEW":
                await to_running()
            inp = fresh
    elif status == "BLOCKED":
        if not pending:
            return Outcome(task_id, "SKIPPED", reporter.run_id, error="tugas BLOCKED bukan karena persetujuan AI Engine (tidak ada checkpoint menunggu)")
        if decision is None:
            return Outcome(task_id, "BLOCKED", reporter.run_id, approvals_needed=pending)
        await to_running()
        inp = Command(resume=decision)
    else:
        return Outcome(task_id, "SKIPPED", reporter.run_id, error=f"tugas berstatus {status}, tidak ada yang dikerjakan")

    deps = build_deps(settings, factory, reporter, agents, int(snapshot.values.get("tokens_used", 0) or 0))
    graph = build_graph(deps).compile(checkpointer=checkpointer)
    log.info("tugas %s: mulai (%s, run %s)", task_id, "lanjut" if inp is None or isinstance(inp, Command) else "baru", reporter.run_id)
    try:
        out = await asyncio.wait_for(graph.ainvoke(inp, config), timeout=settings.workflow_timeout_seconds)
    except TaskAborted:
        log.info("tugas %s dibatalkan dari luar", task_id)
        await reporter.all_idle()
        return Outcome(task_id, "CANCELLED", reporter.run_id, tokens=deps.budget.used)
    except Exception as e:  # noqa: BLE001 — setiap kegagalan harus berakhir FAILED di Go
        msg = "workflow melewati batas waktu" if isinstance(e, TimeoutError) else f"{type(e).__name__}: {e}"
        log.warning("tugas %s gagal: %s", task_id, msg)
        try:
            await go.transition(task_id, "FAILED", error=msg[:5000], run_id=reporter.run_id)
        except (GoError, Exception) as e2:  # noqa: BLE001
            log.warning("tidak bisa menandai tugas %s FAILED: %s", task_id, e2)
        await reporter.all_idle()
        return Outcome(task_id, "FAILED", reporter.run_id, error=msg, tokens=deps.budget.used)

    await reporter.all_idle()
    if out.get("__interrupt__"):
        needed = []
        for i in out["__interrupt__"]:
            needed.extend((i.value or {}).get("approval_needed", []))
        return Outcome(task_id, "BLOCKED", reporter.run_id, approvals_needed=needed, tokens=deps.budget.used, plan=out.get("plan", []))
    return Outcome(
        task_id,
        "COMPLETED",
        reporter.run_id,
        result=out.get("final", ""),
        tokens=deps.budget.used,
        models=out.get("models", {}),
        plan=out.get("plan", []),
    )
