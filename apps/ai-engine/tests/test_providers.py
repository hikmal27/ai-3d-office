"""Provider factory: pilihan model mengikuti data agent dan .env, bukan kode agent."""

import asyncio
import json
import threading
from http.server import BaseHTTPRequestHandler, HTTPServer

import pytest
from langchain_core.messages import HumanMessage

from aio_engine.llm import BudgetExceeded, FakeChatModel, LLMTimeout, TokenBudget, call_llm
from aio_engine.providers import ModelSpec, ProviderFactory, ProviderUnavailable


def with_key(settings, **kw):
    return settings.model_copy(update={"openai_api_key": settings.openai_api_key.__class__("sk-test"), **kw})


def test_agent_cloud_memakai_modelnya_sendiri(settings):
    f = ProviderFactory(with_key(settings))
    assert f.resolve(ModelSpec("openai", "gpt-6.3-astra", "cloud")).label() == "openai:gpt-6.3-astra"
    # Model kosong → default dari .env.
    assert f.resolve(ModelSpec("openai", None, "cloud")).model == settings.openai_model


def test_ganti_model_lewat_env_tanpa_ubah_kode(settings):
    f = ProviderFactory(with_key(settings, openai_model="gpt-6.2-sol"))
    assert f.resolve(ModelSpec(None, None, None)).label() == "openai:gpt-6.2-sol"


def test_ollama_nonaktif_jatuh_ke_cloud_dengan_catatan(settings):
    r = ProviderFactory(with_key(settings)).resolve(ModelSpec("ollama", "llama3.1:8b", "local"))
    assert (r.provider, r.model) == ("openai", settings.openai_model)
    assert "Ollama dimatikan" in r.note


def test_ollama_tanpa_fallback_ditolak(settings):
    with pytest.raises(ProviderUnavailable):
        ProviderFactory(with_key(settings, fallback_to_cloud=False)).resolve(ModelSpec("ollama", "x", "local"))


def test_runtime_local_tanpa_provider_berarti_ollama(settings):
    r = ProviderFactory(with_key(settings, ollama_enabled=True)).resolve(ModelSpec(None, "qwen3:4b", "local"))
    assert (r.provider, r.model, r.note) == ("ollama", "qwen3:4b", "")


def test_provider_tak_dikenal_dan_tanpa_kunci(settings):
    r = ProviderFactory(with_key(settings)).resolve(ModelSpec("anthropic", "claude-x", "cloud"))
    assert r.provider == "openai" and "tidak tersedia" in r.note
    with pytest.raises(ProviderUnavailable, match="OPENAI_API_KEY"):
        ProviderFactory(settings).resolve(ModelSpec("openai", None, "cloud"))


def test_objek_openai_dibangun_dengan_batas(settings):
    model, r = ProviderFactory(with_key(settings, openai_base_url="http://127.0.0.1:9/v1")).create(ModelSpec("openai", "gpt-6-luna"))
    assert model.model_name == "gpt-6-luna"
    assert model.max_tokens == settings.llm_max_output_tokens
    assert model.request_timeout == settings.llm_timeout_seconds
    assert str(model.openai_api_base).startswith("http://127.0.0.1:9")


class _FakeOllama(BaseHTTPRequestHandler):
    seen: list[dict] = []

    def do_POST(self):  # noqa: N802
        body = json.loads(self.rfile.read(int(self.headers["Content-Length"])))
        _FakeOllama.seen.append({"path": self.path, "model": body.get("model")})
        line = {
            "model": body.get("model"), "created_at": "2026-01-01T00:00:00Z",
            "message": {"role": "assistant", "content": "halo dari ollama"},
            "done": True, "done_reason": "stop", "prompt_eval_count": 7, "eval_count": 4,
        }
        data = (json.dumps(line) + "\n").encode()
        self.send_response(200)
        self.send_header("Content-Type", "application/x-ndjson")
        self.send_header("Content-Length", str(len(data)))
        self.end_headers()
        self.wfile.write(data)

    def log_message(self, *a):
        pass


async def test_ollama_lewat_server_tiruan(settings):
    srv = HTTPServer(("127.0.0.1", 0), _FakeOllama)
    threading.Thread(target=srv.serve_forever, daemon=True).start()
    try:
        s = settings.model_copy(update={"ollama_enabled": True, "ollama_base_url": f"http://127.0.0.1:{srv.server_port}"})
        model, r = ProviderFactory(s).create(ModelSpec("ollama", "llama3.2:3b", "local"))
        out = await call_llm(model, [HumanMessage("hai")], budget=TokenBudget(1000), timeout=5)
        assert out.text == "halo dari ollama"
        assert out.tokens == 11  # dari prompt_eval_count + eval_count
        assert _FakeOllama.seen[-1] == {"path": "/api/chat", "model": "llama3.2:3b"}
    finally:
        srv.shutdown()


async def test_token_budget_menghentikan_panggilan():
    budget = TokenBudget(limit=30)
    model = FakeChatModel(responder=lambda m: "x" * 200)
    await call_llm(model, [HumanMessage("halo")], budget=budget, timeout=5)
    assert budget.used > 30
    with pytest.raises(BudgetExceeded):
        await call_llm(model, [HumanMessage("lagi")], budget=budget, timeout=5)


async def test_timeout_panggilan_model():
    model = FakeChatModel(responder=lambda m: "lambat", delay=1.0)
    with pytest.raises(LLMTimeout):
        await call_llm(model, [HumanMessage("halo")], budget=TokenBudget(1000), timeout=0.05)


async def test_budget_aman_untuk_paralel():
    budget = TokenBudget(limit=10_000)
    await asyncio.gather(*(budget.charge(10) for _ in range(100)))
    assert budget.used == 1000
