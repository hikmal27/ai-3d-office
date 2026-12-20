"""Panggilan model dengan timeout dan token budget, plus model palsu untuk tes.

Semua agent memanggil model lewat `call_llm`, jadi batas biaya dan waktu berlaku sama untuk
provider apa pun.
"""

from __future__ import annotations

import asyncio
import logging
from dataclasses import dataclass, field
from typing import Any, Awaitable, Callable

from langchain_core.callbacks import AsyncCallbackManagerForLLMRun
from langchain_core.language_models.chat_models import BaseChatModel
from langchain_core.messages import AIMessage, BaseMessage
from langchain_core.outputs import ChatGeneration, ChatResult


class BudgetExceeded(RuntimeError):
    """Token budget tugas habis: workflow dihentikan, tugas menjadi FAILED."""


log = logging.getLogger(__name__)


class LLMTimeout(RuntimeError):
    """Model tidak membalas dalam batas waktu."""


class EmptyModelOutput(RuntimeError):
    """Model membalas tanpa teks.

    `truncated`: jatah token keluaran habis (pada model reasoning bisa habis seluruhnya untuk
    berpikir). Itu soal setelan, bukan galat sementara: mengulang hanya membuang token.
    """

    def __init__(self, finish_reason: str | None, limit_hint: str = ""):
        self.finish_reason = finish_reason
        self.truncated = finish_reason == "length"
        msg = f"model membalas kosong (finish_reason={finish_reason or '-'})"
        if self.truncated:
            msg += f"; batas token keluaran habis sebelum ada jawaban{limit_hint}"
        super().__init__(msg)


@dataclass
class TokenBudget:
    """Batas token SATU tugas, dipakai bersama oleh semua agent yang mengerjakannya."""

    limit: int
    used: int = 0
    _lock: asyncio.Lock = field(default_factory=asyncio.Lock, repr=False)

    @property
    def remaining(self) -> int:
        return max(0, self.limit - self.used)

    def ensure_available(self) -> None:
        if self.used >= self.limit:
            raise BudgetExceeded(f"token budget tugas habis ({self.used}/{self.limit})")

    async def charge(self, tokens: int) -> None:
        async with self._lock:
            self.used += max(0, tokens)


@dataclass(frozen=True)
class LLMResult:
    text: str
    tokens: int


def _text(msg: BaseMessage) -> str:
    c = msg.content
    if isinstance(c, str):
        return c
    # Konten bertipe list (blok): ambil bagian teksnya saja.
    return "".join(p.get("text", "") if isinstance(p, dict) else str(p) for p in c)


def estimate_tokens(text: str) -> int:
    return max(1, len(text) // 4)


async def call_llm(
    model: BaseChatModel,
    messages: list[BaseMessage],
    *,
    budget: TokenBudget,
    timeout: float,
) -> LLMResult:
    budget.ensure_available()
    try:
        msg = await asyncio.wait_for(model.ainvoke(messages), timeout=timeout)
    except TimeoutError as e:
        raise LLMTimeout(f"model tidak membalas dalam {timeout:g} detik") from e
    text = _text(msg)
    usage = getattr(msg, "usage_metadata", None) or {}
    tokens = int(usage.get("total_tokens") or 0)
    if not tokens:
        # Provider tanpa laporan pemakaian: perkiraan kasar, lebih baik daripada tidak dihitung.
        tokens = estimate_tokens("".join(_text(m) for m in messages)) + estimate_tokens(text)
    await budget.charge(tokens)
    finish = (getattr(msg, "response_metadata", None) or {}).get("finish_reason")
    if not text.strip():
        raise EmptyModelOutput(finish, ", naikkan LLM_MAX_OUTPUT_TOKENS")
    if finish == "length":
        log.warning("jawaban model terpotong batas token keluaran (%d karakter); pertimbangkan menaikkan LLM_MAX_OUTPUT_TOKENS", len(text))
    return LLMResult(text=text, tokens=tokens)


# --------------------------------------------------------------------- tes --

Responder = Callable[[list[BaseMessage]], str | Awaitable[str]]


class FakeChatModel(BaseChatModel):
    """Model deterministik untuk tes: jawaban dari fungsi `responder(messages)`.

    Melaporkan usage_metadata seperti provider sungguhan, dan bisa diberi jeda untuk menguji
    eksekusi paralel dan timeout.
    """

    responder: Any
    delay: float = 0.0
    name: str = "fake"
    # Seperti response_metadata provider; "length" = jatah token keluaran habis.
    finish_reason: str | None = None

    @property
    def _llm_type(self) -> str:
        return "fake"

    def _generate(self, messages, stop=None, run_manager=None, **kwargs) -> ChatResult:  # pragma: no cover
        raise NotImplementedError("FakeChatModel hanya async")

    async def _agenerate(
        self,
        messages: list[BaseMessage],
        stop: list[str] | None = None,
        run_manager: AsyncCallbackManagerForLLMRun | None = None,
        **kwargs: Any,
    ) -> ChatResult:
        if self.delay:
            await asyncio.sleep(self.delay)
        out = self.responder(messages)
        if asyncio.iscoroutine(out):
            out = await out
        prompt_tokens = estimate_tokens("".join(_text(m) for m in messages))
        completion_tokens = estimate_tokens(out)
        msg = AIMessage(
            content=out,
            response_metadata={"finish_reason": self.finish_reason} if self.finish_reason else {},
            usage_metadata={
                "input_tokens": prompt_tokens,
                "output_tokens": completion_tokens,
                "total_tokens": prompt_tokens + completion_tokens,
            },
        )
        return ChatResult(generations=[ChatGeneration(message=msg)])
