"""Perlengkapan tes: settings tanpa .env, model palsu, dan Go API tiruan."""

from __future__ import annotations

import json
import re
import time
import uuid
from datetime import datetime, timezone

import httpx
import pytest

from aio_engine.config import Settings
from aio_engine.contract import load_contract
from aio_engine.llm import FakeChatModel
from aio_engine.providers import ProviderFactory


@pytest.fixture
def settings() -> Settings:
    return Settings(
        _env_file=None,
        internal_service_token="t" * 40,
        openai_api_key="",
        database_url="",
        llm_timeout_seconds=5,
        workflow_timeout_seconds=30,
    )


# ------------------------------------------------------------ model palsu --


def last_text(messages) -> str:
    return messages[-1].content if isinstance(messages[-1].content, str) else str(messages[-1].content)


class Script:
    """Jawaban model berdasarkan jenis prompt. Ubah atribut untuk skenario tertentu."""

    def __init__(self):
        self.plan = {
            "subtasks": [
                {"id": "s1", "agent": "research", "title": "Riset pasar", "instructions": "cari data", "depends_on": []},
                {"id": "s2", "agent": "finance", "title": "Hitung biaya", "instructions": "hitung", "depends_on": []},
                {"id": "s3", "agent": "marketing", "title": "Rencana kampanye", "instructions": "susun", "depends_on": ["s1", "s2"]},
            ]
        }
        self.reviews: list[dict] = [{"approved": True, "feedback": "bagus", "revise": []}]
        self.calls: list[str] = []

    def __call__(self, messages) -> str:
        prompt = last_text(messages)
        if "Susun rencana eksekusi" in prompt:
            self.calls.append("plan")
            return "Berikut rencananya:\n```json\n" + json.dumps(self.plan) + "\n```"
        if "Periksa apakah hasil" in prompt:
            self.calls.append("qa")
            r = self.reviews.pop(0) if len(self.reviews) > 1 else self.reviews[0]
            return json.dumps(r)
        if "Susun hasil akhir" in prompt:
            self.calls.append("final")
            return "HASIL AKHIR"
        m = re.search(r"Bagian Anda \((\w+)\)", prompt)
        sid = m.group(1) if m else "?"
        self.calls.append(sid)
        revised = " (revisi)" if "Revisi dari QA" in prompt else ""
        uses = re.findall(r"### Hasil (\w+)", prompt)
        return f"hasil {sid}{revised}" + (f" memakai {','.join(uses)}" if uses else "")


@pytest.fixture
def script() -> Script:
    return Script()


@pytest.fixture
def fake_factory(settings, script):
    """Factory dengan provider 'fake' untuk semua agent (provider lain dianggap tidak ada)."""

    def make(delay: float = 0.0):
        model = FakeChatModel(responder=script, delay=delay)
        f = ProviderFactory(settings.model_copy(update={"default_cloud_provider": "fake"}), builders={"fake": lambda m, s: model})
        return f

    return make


# --------------------------------------------------------------- Go tiruan --

ROSTER = [
    ("supervisor", "orchestrator"),
    ("pm", "manager"),
    ("developer", "backend"),
    ("research", "researcher"),
    ("qa", "qa"),
    ("marketing", "marketing"),
    ("finance", "finance"),
]


def now() -> str:
    return datetime.now(timezone.utc).strftime("%Y-%m-%dT%H:%M:%S.%f")[:-3] + "Z"


class FakeGo:
    """Meniru /internal/v1 Go secukupnya: transisi mengikuti contract.json, klaim/lease seperti
    ClaimTask di Go, run dibuka/ditutup seperti transition(), sisanya dicatat."""

    def __init__(self, settings: Settings, provider: str = "fake"):
        self.contract = load_contract(settings.contract_path)
        self.ws = str(uuid.uuid4())
        self.agents = {
            str(uuid.uuid4()): {"name": n, "role": r, "provider": provider, "model": "m", "runtime": "cloud", "status": "IDLE"}
            for n, r in ROSTER
        }
        self.tasks: dict[str, dict] = {}
        self.runs: dict[str, list[dict]] = {}
        self.leases: dict[str, tuple[str, float]] = {}
        self.approvals: dict[str, list[dict]] = {}
        self.artifacts: dict[str, dict[str, dict]] = {}
        self.messages: dict[str, list[dict]] = {}
        self.progress: dict[str, list[tuple]] = {}
        self.log: list[tuple] = []
        self.down = False  # True: semua permintaan 503 (Go mati)

    def agent_id(self, name: str) -> str:
        return next(i for i, a in self.agents.items() if a["name"] == name)

    def name_of(self, agent_id: str | None) -> str | None:
        return self.agents[agent_id]["name"] if agent_id in self.agents else None

    def add_task(self, title="Luncurkan produk", status="QUEUED", assignee=None) -> str:
        tid = str(uuid.uuid4())
        self.tasks[tid] = {"id": tid, "workspace_id": self.ws, "title": title, "description": "detail", "status": status,
                           "assignee_agent_id": assignee, "result": None, "attempts": 0}
        self.runs[tid] = []
        self.approvals[tid] = []
        self.artifacts[tid] = {}
        self.messages[tid] = []
        self.progress[tid] = []
        return tid

    def decide(self, task_id: str, step_key: str, approved: bool) -> None:
        for r in self.approvals[task_id]:
            if r["step_key"] == step_key:
                r["status"] = "APPROVED" if approved else "REJECTED"

    def expire_lease(self, task_id: str) -> None:
        if task_id in self.leases:
            self.leases[task_id] = (self.leases[task_id][0], 0.0)

    def _err(self, status: int, code: str, msg: str = "x") -> httpx.Response:
        return httpx.Response(status, json={"error": {"code": code, "message": msg}})

    def _ok(self, body: dict) -> httpx.Response:
        return httpx.Response(200, json=body)

    def _lease_alive(self, tid: str) -> str | None:
        owner = self.leases.get(tid)
        return owner[0] if owner and owner[1] > time.monotonic() else None

    def _move(self, t: dict, to: str, body: dict) -> httpx.Response | None:
        if not self.contract.can_transition(t["status"], to):
            return self._err(409, "invalid_transition")
        runs = self.runs[t["id"]]
        if body.get("run_id") and body["run_id"] not in {r["id"] for r in runs}:
            return self._err(400, "validation_failed", "run_id bukan run milik tugas ini")
        open_ = [r for r in runs if r["status"] == "RUNNING"]
        close = {"IN_REVIEW": "SUCCEEDED", "COMPLETED": "SUCCEEDED", "FAILED": "FAILED", "CANCELLED": "CANCELLED"}
        if to == "RUNNING" and not open_:
            if not t["assignee_agent_id"]:
                return self._err(409, "invalid_transition")
            runs.append({"id": str(uuid.uuid4()), "status": "RUNNING", "agent_id": t["assignee_agent_id"], "started_at": now()})
        elif to in close:
            for r in open_:
                r["status"], r["summary"], r["error"] = close[to], body.get("summary"), body.get("error")
        t["status"] = to
        if to == "COMPLETED":
            t["result"] = body.get("result")
        if self.contract.is_terminal(to) or to == "BLOCKED":
            self.leases.pop(t["id"], None)
        self.log.append(("task", to, body.get("run_id")))
        return None

    def handler(self, req: httpx.Request) -> httpx.Response:
        if self.down:
            return self._err(503, "unavailable")
        assert req.headers["authorization"] == "Bearer " + "t" * 40
        path = req.url.path.removeprefix("/internal/v1")
        body = json.loads(req.content) if req.content else {}
        if m := re.fullmatch(r"/workspaces/([^/]+)/agents", path):
            if m.group(1) != self.ws:
                return self._err(404, "workspace_not_found")
            return self._ok({"agents": [{"id": i, **a} for i, a in self.agents.items()]})
        if m := re.fullmatch(r"/agents/([^/]+)/status", path):
            a = self.agents.get(m.group(1))
            if not a:
                return self._err(404, "agent_not_found")
            if body["status"] == "COMMUNICATING" and not body.get("peer_agent_id"):
                return self._err(400, "validation_failed")
            a["status"] = body["status"]
            self.log.append(("agent", a["name"], body["status"], body.get("peer_agent_id")))
            return self._ok({"agent": {"id": m.group(1), **a}})
        if m := re.fullmatch(r"/agents/([^/]+)/messages", path):
            self.messages[body["task_id"]].append({"from": self.name_of(m.group(1)), "to": self.name_of(body.get("to_agent_id")), "content": body["content"]})
            return httpx.Response(201, json={"message": {}})
        m = re.fullmatch(r"/tasks/([^/]+)(/[a-z-]+)?", path)
        if not m:
            return self._err(404, "not_found")
        t = self.tasks.get(m.group(1))
        if not t:
            return self._err(404, "task_not_found")
        tid, action = t["id"], m.group(2) or ""
        if action == "":
            return self._ok({"task": t, "runs": self.runs[tid], "approval_requests": self.approvals[tid]})
        if action == "/transition":
            to = body["status"]
            if body.get("result") and to != "COMPLETED":
                return self._err(400, "validation_failed")
            if to == "RUNNING" and not t["assignee_agent_id"] and body.get("assignee_agent_id") in self.agents:
                t["assignee_agent_id"] = body["assignee_agent_id"]
            return self._move(t, to, body) or self._ok({"task": t})
        if action == "/claim":
            worker = body["worker_id"]
            if holder := self._lease_alive(tid):
                return self._ok({"claimed": False, "reason": "sedang dikerjakan worker " + ("ini" if holder == worker else "lain")})
            decisions = None
            if t["status"] == "QUEUED":
                if not t["assignee_agent_id"]:
                    t["assignee_agent_id"] = body.get("assignee_agent_id")
                self._move(t, "RUNNING", {})
                mode = "start"
            elif t["status"] in ("RUNNING", "IN_REVIEW"):
                mode = "recover"
            elif t["status"] == "BLOCKED":
                reqs = self.approvals[tid]
                if not reqs:
                    return self._ok({"claimed": False, "reason": "tugas BLOCKED bukan karena persetujuan langkah"})
                if any(r["status"] == "PENDING" for r in reqs):
                    return self._ok({"claimed": False, "reason": "menunggu persetujuan"})
                decisions = {r["step_key"]: r["status"] == "APPROVED" for r in reqs}
                self._move(t, "RUNNING", {})
                mode = "resume"
            else:
                return self._ok({"claimed": False, "reason": f"status {t['status']}"})
            self.leases[tid] = (worker, time.monotonic() + body["lease_seconds"])
            t["attempts"] += 1
            runs = self.runs[tid]
            run_id = next((r["id"] for r in runs if r["status"] == "RUNNING"), runs[-1]["id"] if runs else None)
            self.log.append(("claim", worker, mode, t["attempts"]))
            return self._ok({"claimed": True, "mode": mode, "task": t, "run_id": run_id, "attempt": t["attempts"], "decisions": decisions})
        if action == "/heartbeat":
            if self.contract.is_terminal(t["status"]):
                return self._ok({"status": t["status"], "cancel": True, "lease_ok": False})
            owner = self.leases.get(tid)
            if owner and owner[0] != body["worker_id"]:
                return self._ok({"status": t["status"], "cancel": False, "lease_ok": False})
            if owner:
                self.leases[tid] = (owner[0], time.monotonic() + body["lease_seconds"])
            return self._ok({"status": t["status"], "cancel": False, "lease_ok": True})
        if action == "/release":
            if self.leases.get(tid, ("",))[0] == body["worker_id"]:
                self.leases.pop(tid)
            self.log.append(("release", body["worker_id"]))
            return self._ok({"released": True})
        if action == "/progress":
            if self.contract.is_terminal(t["status"]):
                return self._err(409, "invalid_transition")
            self.progress[tid].append((body.get("percent"), body["message"]))
            return self._ok({"task": t})
        if action == "/approval-requests":
            if t["status"] not in ("RUNNING", "BLOCKED"):
                return self._err(409, "invalid_transition")
            have = {r["step_key"] for r in self.approvals[tid]}
            for st in body["steps"]:
                if st["key"] not in have:
                    self.approvals[tid].append({"id": str(uuid.uuid4()), "step_key": st["key"], "title": st["title"],
                                                "agent": self.name_of(st.get("agent_id")), "status": "PENDING"})
            if t["status"] == "RUNNING":
                self._move(t, "BLOCKED", body)
            return self._ok({"approval_requests": self.approvals[tid]})
        if action == "/artifacts":
            if body.get("run_id") and body["run_id"] not in {r["id"] for r in self.runs[tid]}:
                return self._err(400, "validation_failed")
            self.artifacts[tid][body["name"]] = body
            return self._ok({"artifact": {"id": str(uuid.uuid4()), **{k: v for k, v in body.items() if k != "content"}}})
        return self._err(404, "not_found")

    def transport(self) -> httpx.MockTransport:
        return httpx.MockTransport(self.handler)

    def task_log(self) -> list[str]:
        return [e[1] for e in self.log if e[0] == "task"]


@pytest.fixture
def fake_go(settings) -> FakeGo:
    return FakeGo(settings)
