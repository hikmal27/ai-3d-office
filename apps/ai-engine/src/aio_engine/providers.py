"""Provider factory: memilih model untuk setiap agent dari data agent di Go.

Agent di database punya `provider`, `model`, dan `runtime` (local/cloud). Factory ini
menerjemahkannya ke klien LangChain. Mengganti model agent = mengubah data agent
(PUT /api/v1/agents/:id) atau .env, BUKAN kode agent.

Aturan:
  - runtime local atau provider "ollama"  → Ollama, bila OLLAMA_ENABLED.
    Ollama mati + FALLBACK_TO_CLOUD → provider cloud default (dicatat sebagai alasan).
  - provider yang terdaftar dan terkonfigurasi → provider itu.
  - provider tidak dikenal / tanpa kredensial → provider cloud default (dicatat).
  - model kosong, atau model milik provider lain setelah fallback → model default provider.
"""

from __future__ import annotations

from dataclasses import dataclass
from typing import Callable

from langchain_core.language_models.chat_models import BaseChatModel

from .config import Settings


class ProviderUnavailable(RuntimeError):
    pass


@dataclass(frozen=True)
class ModelSpec:
    """Pilihan model satu agent, persis seperti tersimpan di Go."""

    provider: str | None = None
    model: str | None = None
    runtime: str | None = None


@dataclass(frozen=True)
class Resolved:
    provider: str
    model: str
    # Kosong bila sesuai permintaan; berisi alasan bila factory memilih yang lain.
    note: str = ""

    def label(self) -> str:
        return f"{self.provider}:{self.model}" + (f" ({self.note})" if self.note else "")


Builder = Callable[[str, Settings], BaseChatModel]


def _openai(model: str, s: Settings) -> BaseChatModel:
    from langchain_openai import ChatOpenAI

    kwargs: dict = {
        "model": model,
        "api_key": s.openai_api_key.get_secret_value(),
        "timeout": s.llm_timeout_seconds,
        "max_retries": 2,
        "max_tokens": s.llm_max_output_tokens,
    }
    if s.openai_base_url:
        kwargs["base_url"] = s.openai_base_url
    if s.openai_reasoning_effort:
        kwargs["reasoning_effort"] = s.openai_reasoning_effort
    return ChatOpenAI(**kwargs)


def _ollama(model: str, s: Settings) -> BaseChatModel:
    from langchain_ollama import ChatOllama

    return ChatOllama(
        model=model,
        base_url=s.ollama_base_url,
        num_predict=s.llm_max_output_tokens,
        client_kwargs={"timeout": s.llm_timeout_seconds},
    )


class ProviderFactory:
    def __init__(self, settings: Settings, builders: dict[str, Builder] | None = None):
        self.s = settings
        self.builders: dict[str, Builder] = {"openai": _openai, "ollama": _ollama}
        if builders:
            self.builders.update(builders)

    # ----------------------------------------------------------- keputusan --

    def available(self, provider: str) -> bool:
        if provider not in self.builders:
            return False
        if provider == "openai":
            return bool(self.s.openai_api_key.get_secret_value())
        if provider == "ollama":
            return self.s.ollama_enabled
        return True  # provider tambahan (mis. palsu di tes) dianggap siap

    def default_model(self, provider: str) -> str:
        return {"openai": self.s.openai_model, "ollama": self.s.ollama_model}.get(provider, "default")

    def resolve(self, spec: ModelSpec) -> Resolved:
        wanted = (spec.provider or "").strip().lower()
        if spec.runtime == "local" and not wanted:
            wanted = "ollama"
        if not wanted:
            wanted = self.s.default_cloud_provider

        if self.available(wanted):
            return Resolved(wanted, spec.model or self.default_model(wanted))

        if wanted == "ollama" and not self.s.fallback_to_cloud:
            raise ProviderUnavailable("Ollama dimatikan (OLLAMA_ENABLED=false) dan FALLBACK_TO_CLOUD=false")
        fallback = self.s.default_cloud_provider
        if not self.available(fallback):
            raise ProviderUnavailable(
                f"provider {wanted!r} tidak tersedia dan provider cadangan {fallback!r} belum dikonfigurasi "
                "(isi OPENAI_API_KEY di apps/ai-engine/.env)"
            )
        reason = "Ollama dimatikan" if wanted == "ollama" else f"provider {wanted!r} tidak tersedia"
        # Model provider lain (mis. llama3.1:8b) tidak berarti apa-apa bagi cadangan.
        return Resolved(fallback, self.default_model(fallback), f"cadangan: {reason}")

    def create(self, spec: ModelSpec) -> tuple[BaseChatModel, Resolved]:
        r = self.resolve(spec)
        return self.builders[r.provider](r.model, self.s), r
