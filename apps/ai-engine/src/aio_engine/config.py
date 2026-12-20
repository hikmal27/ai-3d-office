"""Konfigurasi dari environment atau apps/ai-engine/.env.

Semua angka batas (timeout, token budget, jumlah subtask) bisa diubah tanpa menyentuh kode.
"""

from __future__ import annotations

from pathlib import Path

from pydantic import Field, SecretStr
from pydantic_settings import BaseSettings, SettingsConfigDict

ENGINE_DIR = Path(__file__).resolve().parents[2]
REPO_DIR = ENGINE_DIR.parents[1]


class Settings(BaseSettings):
    model_config = SettingsConfigDict(env_file=ENGINE_DIR / ".env", env_file_encoding="utf-8", extra="ignore")

    # --- Go API (/internal/v1) ---
    go_api_url: str = "http://127.0.0.1:8080"
    internal_service_token: SecretStr = SecretStr("")

    # --- checkpoint LangGraph (PostgreSQL). Kosong = di memori (hilang saat proses berhenti).
    database_url: SecretStr = SecretStr("")
    checkpoint_schema: str = "langgraph"

    # --- provider ---
    openai_api_key: SecretStr = SecretStr("")
    # Kosong = api.openai.com. Isi untuk server kompatibel OpenAI (mis. OpenRouter).
    openai_base_url: str = ""
    openai_model: str = "gpt-6-luna"
    # Kosong = biarkan default model. Model penalaran OpenAI menghitung token berpikir ke batas
    # keluaran; "low" menjaga jawaban tetap muat di LLM_MAX_OUTPUT_TOKENS.
    openai_reasoning_effort: str = "low"
    ollama_enabled: bool = False
    ollama_base_url: str = "http://127.0.0.1:11434"
    ollama_model: str = "llama3.2:3b"
    # Provider cloud untuk agent tanpa provider yang tersedia, dan untuk fallback lokal.
    default_cloud_provider: str = "openai"
    # Agent `runtime: local` memakai cloud bila Ollama mati (risiko roadmap: model lokal habis).
    fallback_to_cloud: bool = True

    # --- worker (Redis Streams dari Go) ---
    redis_url: str = "redis://127.0.0.1:6379/0"
    queue_stream: str = "aio:tasks:queued"
    queue_group: str = "aio-engine"
    worker_concurrency: int = Field(2, ge=1, le=16)
    dead_letter_stream: str = "aio:tasks:dead"
    # Kosong = <hostname>-<pid>. Identitas pemegang lease di Go.
    worker_id: str = ""
    # Lease tugas di Go dan heartbeat yang memperpanjangnya (juga membawa sinyal batal).
    lease_seconds: int = Field(60, ge=10, le=3600)
    heartbeat_seconds: float = Field(15, gt=0)
    # Percobaan per tugas (klaim di Go) sebelum galat sementara dianggap gagal permanen.
    max_attempts: int = Field(3, ge=1, le=10)
    retry_backoff_seconds: float = Field(20, ge=0)
    # Pesan yang terkirim ke worker tetapi belum diklaim (worker mati / Go tak terjangkau)
    # diambil alih setelah diam selama ini, sampai MAX_DELIVERIES kali lalu dead-letter.
    reclaim_idle_seconds: float = Field(60, gt=0)
    max_deliveries: int = Field(5, ge=1, le=50)

    # --- batas ---
    llm_timeout_seconds: float = Field(60, gt=0)
    # Plafon per panggilan, termasuk token reasoning (gpt-5/6: bisa habis untuk berpikir saja).
    llm_max_output_tokens: int = Field(8000, gt=0)
    task_token_budget: int = Field(60_000, gt=0)
    workflow_timeout_seconds: float = Field(900, gt=0)
    max_subtasks: int = Field(6, ge=1, le=20)
    max_parallel: int = Field(4, ge=1, le=16)
    max_revisions: int = Field(1, ge=0, le=5)

    # contract.json dibangkitkan dari TypeScript (npm run contract:export).
    contract_path: Path = REPO_DIR / "apps" / "api" / "internal" / "contract" / "contract.json"


def load_settings(**overrides) -> Settings:
    return Settings(**overrides)
