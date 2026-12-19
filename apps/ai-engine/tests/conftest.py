"""Perlengkapan tes: settings tanpa .env, model palsu, dan Go API tiruan."""

from __future__ import annotations

import json
import re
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
    """Meniru /internal/v1 Go secukupnya: transisi mengikuti contract.json, run dibuka/ditutup
    seperti transition() di Go, status agent dicatat."""

    def __init__(self, settings: Settings, provider: str = "fake"):
        self.contract = load_contract(settings.contract_path)
        self.ws = str(uuid.uuid4())
        self.agents = {
            str(uuid.uuid4()): {"name": n, "role": r, "provider": provider, "model": "m", "runtime": "cloud", "status": "IDLE"}
            for n, r in ROSTER
        }
        self.tasks: dict[str, dict] = {}
        self.runs: dict[str, list[dict]] = {}
        self.log: list[tuple] = []

    def agent_id(self, name: str) -> str:
        return next(i for i, a in self.agents.items() if a["name"] == name)

    def add_task(self, title="Luncurkan produk", status="QUEUED", assignee=None) -> str:
        tid = str(uuid.uuid4())
        self.tasks[tid] = {"id": tid, "workspace_id": self.ws, "title": title, "description": "detail", "status": status,
                           "assignee_agent_id": assignee, "result": None}
        self.runs[tid] = []
        return tid

    def _err(self, status: int, code: str, msg: str = "x") -> httpx.Response:
        return httpx.Response(status, json={"error": {"code": code, "message": msg}})

    def handler(self, req: httpx.Request) -> httpx.Response:
        assert req.headers["authorization"] == "Bearer " + "t" * 40
        path = req.url.path.removeprefix("/internal/v1")
        body = json.loads(req.content) if req.content else {}
        if m := re.fullmatch(r"/workspaces/([^/]+)/agents", path):
            if m.group(1) != self.ws:
                return self._err(404, "workspace_not_found")
            return httpx.Response(200, json={"agents": [{"id": i, **a} for i, a in self.agents.items()]})
        if m := re.fullmatch(r"/tasks/([^/]+)", path):
            t = self.tasks.get(m.group(1))
            if not t:
                return self._err(404, "task_not_found")
            return httpx.Response(200, json={"task": t, "runs": self.runs[t["id"]]})
        if m := re.fullmatch(r"/tasks/([^/]+)/transition", path):
            t = self.tasks.get(m.group(1))
            if not t:
                return self._err(404, "task_not_found")
            to = body["status"]
            if body.get("result") and to != "COMPLETED":
                return self._err(400, "validation_failed")
            if not self.contract.can_transition(t["status"], to):
                return self._err(409, "invalid_transition")
            if to == "RUNNING" and not t["assignee_agent_id"]:
                if body.get("assignee_agent_id") not in self.agents:
                    return self._err(409, "invalid_transition")
                t["assignee_agent_id"] = body["assignee_agent_id"]
            runs = self.runs[t["id"]]
            if body.get("run_id") and body["run_id"] not in {r["id"] for r in runs}:
                return self._err(400, "validation_failed", "run_id bukan run milik tugas ini")
            open_ = [r for r in runs if r["status"] == "RUNNING"]
            close = {"IN_REVIEW": "SUCCEEDED", "COMPLETED": "SUCCEEDED", "FAILED": "FAILED", "CANCELLED": "CANCELLED"}
            if to == "RUNNING" and not open_:
                runs.append({"id": str(uuid.uuid4()), "status": "RUNNING", "agent_id": t["assignee_agent_id"], "started_at": now()})
            elif to in close:
                for r in open_:
                    r["status"], r["summary"], r["error"] = close[to], body.get("summary"), body.get("error")
            t["status"] = to
            if to == "COMPLETED":
                t["result"] = body.get("result")
            self.log.append(("task", to, body.get("run_id")))
            return httpx.Response(200, json={"task": t})
        if m := re.fullmatch(r"/agents/([^/]+)/status", path):
            a = self.agents.get(m.group(1))
            if not a:
                return self._err(404, "agent_not_found")
            if body["status"] == "COMMUNICATING" and not body.get("peer_agent_id"):
                return self._err(400, "validation_failed")
            a["status"] = body["status"]
            self.log.append(("agent", a["name"], body["status"], body.get("peer_agent_id")))
            return httpx.Response(200, json={"agent": {"id": m.group(1), **a}})
        return self._err(404, "not_found")

    def transport(self) -> httpx.MockTransport:
        return httpx.MockTransport(self.handler)

    def task_log(self) -> list[str]:
        return [e[1] for e in self.log if e[0] == "task"]


@pytest.fixture
def fake_go(settings) -> FakeGo:
    return FakeGo(settings)
