"""Workflow LangGraph: supervisor → (persetujuan) → specialist paralel → QA → hasil akhir.

    plan ──► gate ──► [await_approval] ──► schedule ──► work × N (paralel, per gelombang)
                                              ▲   │            │
                                              │   └──► qa ◄────┘ (setelah semua selesai)
                                              │         │
                                              └─revisi──┤
                                                        └──► finalize ──► END

- `schedule` mengirim (Send) setiap subtask yang dependensinya sudah selesai. Subtask satu
  gelombang berjalan paralel; gelombang berikutnya menunggu semuanya selesai.
- `await_approval` memakai interrupt(): workflow berhenti, checkpoint tersimpan, dan
  dilanjutkan dengan Command(resume={subtask_id: true/false}).
- State hanya berisi data yang bisa diserialisasi (checkpoint). Klien model, reporter, dan
  token budget dibawa `Deps`, dibuat ulang setiap eksekusi.
"""

from __future__ import annotations

import asyncio
import operator
from dataclasses import dataclass, field
from typing import Annotated, Any, TypedDict

from langchain_core.language_models.chat_models import BaseChatModel
from langchain_core.messages import HumanMessage, SystemMessage
from langgraph.graph import END, START, StateGraph
from langgraph.types import Send, interrupt

from .agents import QA, SPECIALISTS, SUPERVISOR, Specialist, specialist_menu
from .config import Settings
from .llm import TokenBudget, call_llm
from .plan import fallback_plan, parse_plan, parse_review, render_plan_prompt, render_review_prompt
from .providers import ModelSpec, ProviderFactory, Resolved
from .reporter import Reporter

RESULT_LIMIT = 20_000


def merge_results(old: dict | None, new: dict | None) -> dict:
    """Reducer hasil subtask. Nilai None = hapus (dipakai saat QA meminta revisi)."""
    out = dict(old or {})
    for k, v in (new or {}).items():
        if v is None:
            out.pop(k, None)
        else:
            out[k] = v
    return out


class WorkflowState(TypedDict, total=False):
    task: dict  # {id, title, description}
    plan: list[dict]
    plan_note: str
    approvals: dict[str, bool]
    results: Annotated[dict[str, dict], merge_results]
    review: dict
    revision: int
    final: str
    tokens_used: Annotated[int, operator.add]
    models: Annotated[dict[str, str], merge_results]  # role → "provider:model (catatan)"


@dataclass
class Deps:
    """Semua yang dibutuhkan node, di luar state (tidak masuk checkpoint)."""

    settings: Settings
    factory: ProviderFactory
    reporter: Reporter
    budget: TokenBudget
    # role key (supervisor/qa/research/…) → spesifikasi model agent Go yang mengerjakannya.
    specs: dict[str, ModelSpec] = field(default_factory=dict)
    # Specialist tanpa agent Go dikerjakan agent lain (mis. supervisor): role → role pengganti.
    stand_in: dict[str, str] = field(default_factory=dict)
    _models: dict[str, tuple[BaseChatModel, Resolved]] = field(default_factory=dict)
    _sem: asyncio.Semaphore | None = None

    def model(self, role: str) -> tuple[BaseChatModel, Resolved]:
        if role not in self._models:
            spec = self.specs.get(role) or self.specs.get(self.stand_in.get(role, ""), ModelSpec())
            self._models[role] = self.factory.create(spec)
        return self._models[role]

    def actor(self, role: str) -> str:
        """Role yang tampil bergerak di kantor untuk pekerjaan `role`."""
        return self.stand_in.get(role, role)

    @property
    def sem(self) -> asyncio.Semaphore:
        if self._sem is None:
            self._sem = asyncio.Semaphore(self.settings.max_parallel)
        return self._sem

    async def ask(self, role: str, spec: Specialist, prompt: str) -> tuple[str, int, str]:
        await self.reporter.ensure_active()  # cooperative stop sebelum setiap panggilan model
        model, resolved = self.model(role)
        r = await call_llm(
            model,
            [SystemMessage(spec.system), HumanMessage(prompt)],
            budget=self.budget,
            timeout=self.settings.llm_timeout_seconds,
        )
        return r.text.strip(), r.tokens, resolved.label()


def _descendants(plan: list[dict], ids: set[str]) -> set[str]:
    out = set(ids)
    changed = True
    while changed:
        changed = False
        for s in plan:
            if s["id"] not in out and any(d in out for d in s["depends_on"]):
                out.add(s["id"])
                changed = True
    return out


def _pick_fallback_specialist(task: dict) -> str:
    text = f"{task.get('title', '')} {task.get('description') or ''}".lower()
    hints = {
        "developer": ("kode", "api", "bug", "deploy", "teknis", "code", "backend", "frontend"),
        "finance": ("anggaran", "biaya", "budget", "keuangan", "harga", "cost"),
        "marketing": ("kampanye", "marketing", "iklan", "konten", "seo", "copy"),
        "pm": ("jadwal", "rencana", "timeline", "roadmap", "proyek"),
    }
    for key, words in hints.items():
        if any(w in text for w in words):
            return key
    return "research"


def build_graph(deps: Deps) -> StateGraph:
    s = deps.settings
    rep = deps.reporter

    # ----------------------------------------------------------------- plan --
    async def plan(state: WorkflowState) -> dict:
        await rep.ensure_active()
        task = state["task"]
        actor = deps.actor("supervisor")
        await rep.agent_status(actor, "THINKING")
        prompt = render_plan_prompt(task["title"], task.get("description") or "", specialist_menu(), s.max_subtasks)
        text, tokens, label = await deps.ask("supervisor", SUPERVISOR, prompt)
        subtasks, note = parse_plan(text, max_subtasks=s.max_subtasks)
        if subtasks is None:
            subtasks = fallback_plan(task["title"], task.get("description") or "", _pick_fallback_specialist(task))
            note = f"{note}; dipakai rencana satu langkah"
        first = deps.actor(subtasks[0]["agent"])
        if first != actor:
            await rep.agent_status(actor, "COMMUNICATING", peer_role=first)
        for st in subtasks:
            await rep.message("supervisor", st["agent"], f"Tolong kerjakan {st['id']}: {st['title']}")
        await rep.progress(10, f"rencana: {len(subtasks)} langkah", role_key="supervisor")
        await rep.agent_status(actor, "IDLE")
        return {
            "plan": subtasks,
            "plan_note": note.strip("; "),
            "results": {},
            "approvals": {},
            "revision": 0,
            "tokens_used": tokens,
            "models": {"supervisor": label},
        }

    # ------------------------------------------------------------ approvals --
    def pending_approvals(state: WorkflowState) -> list[dict]:
        decided = state.get("approvals") or {}
        return [st for st in state["plan"] if st["requires_approval"] and st["id"] not in decided]

    async def gate(state: WorkflowState) -> dict:
        pending = pending_approvals(state)
        if pending:
            names = ", ".join(f"{p['id']} ({p['title']})" for p in pending)
            await rep.request_approval(
                [{"key": p["id"], "title": p["title"], "role": p["agent"]} for p in pending],
                f"menunggu persetujuan: {names}"[:5000],
            )
        return {}

    async def await_approval(state: WorkflowState) -> dict:
        # Satu-satunya isi node ini: node diulang dari awal saat dilanjutkan, jadi efek
        # samping (laporan BLOCKED) sengaja di node `gate` sebelumnya.
        pending = pending_approvals(state)
        decision = interrupt({"approval_needed": [{"id": p["id"], "title": p["title"], "agent": p["agent"]} for p in pending]})
        if not isinstance(decision, dict):
            decision = {}
        approvals = {p["id"]: bool(decision.get(p["id"], decision.get("*", False))) for p in pending}
        skipped = {
            pid: {"agent": next(p["agent"] for p in pending if p["id"] == pid), "output": "(dilewati: langkah ini tidak disetujui)", "skipped": True}
            for pid, ok in approvals.items()
            if not ok
        }
        return {"approvals": approvals, "results": skipped}

    def after_gate(state: WorkflowState) -> str:
        return "await_approval" if pending_approvals(state) else "schedule"

    # ------------------------------------------------------------- schedule --
    async def schedule(state: WorkflowState) -> dict:
        await rep.ensure_active()
        return {}

    def route(state: WorkflowState) -> list[Send] | str:
        done = state.get("results") or {}
        ready = [st for st in state["plan"] if st["id"] not in done and all(d in done for d in st["depends_on"])]
        if ready:
            ids = [x["id"] for x in state["plan"]]
            return [
                Send("work", {"subtask": st, "results": done, "task": state["task"], "review": state.get("review") or {}, "plan_ids": ids})
                for st in ready
            ]
        return "qa"

    # ----------------------------------------------------------------- work --
    async def work(payload: dict) -> dict:
        st, task, done = payload["subtask"], payload["task"], payload["results"]
        spec = SPECIALISTS[st["agent"]]
        actor = deps.actor(spec.key)
        async with deps.sem:
            await rep.ensure_active()
            if st["depends_on"]:
                dep = st["depends_on"][0]
                peer = deps.actor(done[dep]["agent"])
                if peer != actor:
                    await rep.agent_status(actor, "COMMUNICATING", peer_role=peer)
                for d in st["depends_on"]:
                    await rep.message(done[d]["agent"], spec.key, f"Hasil {d} saya serahkan untuk {st['id']}: {st['title']}")
            await rep.agent_status(actor, "WORKING")
            context = "\n\n".join(f"### Hasil {d} ({done[d]['agent']})\n{done[d]['output']}" for d in st["depends_on"])
            note = (payload.get("review") or {}).get("notes", {}).get(st["id"])
            prompt = (
                f"Tugas utama: {task['title']}\n{task.get('description') or ''}\n\n"
                f"Bagian Anda ({st['id']}): {st['title']}\n{st['instructions']}"
                + (f"\n\nMasukan yang perlu Anda pakai:\n{context}" if context else "")
                + (f"\n\nRevisi dari QA untuk bagian ini:\n{note}" if note else "")
            )
            text, tokens, label = await deps.ask(spec.key, spec, prompt)
            await rep.agent_status(actor, "COMPLETED")
            await rep.artifact("subtask", f"{st['id']} — {st['title']}"[:200], text)
            total = len(payload.get("plan_ids") or []) or 1
            finished = len([k for k in done if k in (payload.get("plan_ids") or [])]) + 1
            await rep.progress(min(85, 10 + int(75 * finished / total)), f"{st['id']} selesai ({spec.title})", role_key=spec.key)
        return {
            "results": {st["id"]: {"agent": spec.key, "output": text, "model": label}},
            "tokens_used": tokens,
            "models": {spec.key: label},
        }

    # ------------------------------------------------------------------- qa --
    async def qa(state: WorkflowState) -> dict:
        await rep.ensure_active()
        task, plan_, results = state["task"], state["plan"], state["results"]
        await rep.task_status("IN_REVIEW", summary=f"{len(plan_)} subtask selesai, diperiksa QA")
        await rep.progress(88, "QA memeriksa hasil", role_key="qa")
        actor = deps.actor("qa")
        await rep.agent_status(actor, "REVIEWING")
        prompt = render_review_prompt(task["title"], task.get("description") or "", results, plan_)
        text, tokens, label = await deps.ask("qa", QA, prompt)
        review = parse_review(text, {st["id"] for st in plan_ if not results.get(st["id"], {}).get("skipped")})
        await rep.agent_status(actor, "IDLE")
        update: dict[str, Any] = {"review": review, "tokens_used": tokens, "models": {"qa": label}}
        if not review["approved"] and state.get("revision", 0) < s.max_revisions:
            redo = _descendants(plan_, set(review["revise"]))
            update["results"] = {sid: None for sid in redo}
            update["revision"] = state.get("revision", 0) + 1
            await rep.task_status("RUNNING", reason=f"revisi QA: {', '.join(sorted(redo))}"[:5000])
        return update

    def after_qa(state: WorkflowState) -> str:
        done = state.get("results") or {}
        return "schedule" if any(st["id"] not in done for st in state["plan"]) else "finalize"

    # ------------------------------------------------------------- finalize --
    async def finalize(state: WorkflowState) -> dict:
        await rep.ensure_active()
        task, plan_, results = state["task"], state["plan"], state["results"]
        actor = deps.actor("supervisor")
        await rep.agent_status(actor, "WORKING")
        await rep.progress(95, "menyusun hasil akhir", role_key="supervisor")
        parts = "\n\n".join(f"### {st['id']} — {st['title']} ({st['agent']})\n{results[st['id']]['output']}" for st in plan_)
        review = state.get("review") or {}
        prompt = (
            f"Tugas:\nJUDUL: {task['title']}\nDETAIL: {task.get('description') or '-'}\n\n"
            f"Hasil kerja tim:\n{parts}\n\nPenilaian QA: {review.get('feedback') or '-'}\n\n"
            "Susun hasil akhir untuk pengguna: jawaban langsung atas tugas, terstruktur dengan "
            "judul bagian bila perlu. Jangan menyebut proses internal tim."
        )
        text, tokens, label = await deps.ask("supervisor", SUPERVISOR, prompt)
        final = text if len(text) <= RESULT_LIMIT else text[: RESULT_LIMIT - 40] + "\n\n[dipotong: melebihi batas hasil]"
        await rep.artifact("report", "Hasil akhir", text)
        await rep.task_status(
            "COMPLETED",
            summary=f"selesai: {len(plan_)} subtask, {state.get('revision', 0)} revisi, ±{deps.budget.used} token",
            result=final,
        )
        await rep.agent_status(actor, "IDLE")
        return {"final": final, "tokens_used": tokens, "models": {"supervisor": label}}

    g = StateGraph(WorkflowState)
    g.add_node("plan", plan)
    g.add_node("gate", gate)
    g.add_node("await_approval", await_approval)
    g.add_node("schedule", schedule)
    g.add_node("work", work)
    g.add_node("qa", qa)
    g.add_node("finalize", finalize)
    g.add_edge(START, "plan")
    g.add_edge("plan", "gate")
    g.add_conditional_edges("gate", after_gate, ["await_approval", "schedule"])
    g.add_edge("await_approval", "schedule")
    g.add_conditional_edges("schedule", route, ["work", "qa"])
    g.add_edge("work", "schedule")
    g.add_conditional_edges("qa", after_qa, ["schedule", "finalize"])
    g.add_edge("finalize", END)
    return g

