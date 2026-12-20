"""Klasifikasi galat: sementara (layak diulang) atau permanen (tugas FAILED).

Diulang: model tidak membalas tepat waktu, balasan kosong tanpa sebab jelas, rate limit, server provider/Go 5xx, koneksi putus.
Tidak diulang: token budget habis, provider tidak dikonfigurasi, kunci API ditolak, permintaan
tidak valid, batas waktu seluruh tugas, jawaban kosong karena batas token keluaran habis. Mengulang galat permanen hanya membuang token.
"""

from __future__ import annotations

import httpx

from .go_client import GoError
from .llm import EmptyModelOutput, LLMTimeout

_TRANSIENT_NAMES = {
    # openai
    "APIConnectionError", "APITimeoutError", "RateLimitError", "InternalServerError",
    # ollama / umum
    "ConnectError", "ReadTimeout", "RemoteProtocolError",
}


def is_transient(e: BaseException) -> bool:
    seen: set[int] = set()
    while e is not None and id(e) not in seen:
        seen.add(id(e))
        if isinstance(e, LLMTimeout):
            return True
        if isinstance(e, EmptyModelOutput):
            return not e.truncated
        if isinstance(e, GoError):
            return e.status >= 500
        if isinstance(e, (httpx.TransportError, httpx.TimeoutException)):
            return True
        if type(e).__name__ in _TRANSIENT_NAMES:
            return True
        status = getattr(e, "status_code", None)
        if isinstance(status, int) and (status == 429 or status >= 500):
            return True
        e = e.__cause__ or e.__context__
    return False
