"""Reporter: cara workflow memberi tahu dunia luar apa yang sedang terjadi.

Workflow tidak tahu tentang Go atau HTTP. Ia memanggil reporter ("research mulai bekerja",
"tugas masuk review"), dan implementasinya yang memutuskan: GoReporter mengirim ke
/internal/v1 (avatar bergerak di kantor 3D), RecordingReporter mencatat untuk tes.
"""

from __future__ import annotations

from dataclasses import dataclass, field
from typing import Protocol


class TaskAborted(RuntimeError):
    """Tugas dibatalkan dari luar (mis. pengguna menekan Batalkan) saat workflow berjalan."""


class Reporter(Protocol):
    async def task_status(
        self, status: str, *, summary: str = "", reason: str = "", error: str = "", result: str = ""
    ) -> None: ...

    async def agent_status(self, role_key: str, status: str, *, peer_role: str | None = None) -> None: ...

    async def agent_idle(self, role_key: str) -> None: ...

    async def ensure_active(self) -> None:
        """Naikkan TaskAborted bila tugas sudah dibatalkan dari luar."""
        ...


class NullReporter:
    async def ensure_active(self) -> None:
        return None

    async def task_status(
        self, status: str, *, summary: str = "", reason: str = "", error: str = "", result: str = ""
    ) -> None:
        return None

    async def agent_status(self, role_key: str, status: str, *, peer_role: str | None = None) -> None:
        return None

    async def agent_idle(self, role_key: str) -> None:
        return None


@dataclass
class RecordingReporter:
    events: list[tuple] = field(default_factory=list)
    result: str = ""
    cancelled: bool = False

    async def ensure_active(self) -> None:
        if self.cancelled:
            raise TaskAborted("tugas dibatalkan")

    async def task_status(
        self, status: str, *, summary: str = "", reason: str = "", error: str = "", result: str = ""
    ) -> None:
        self.events.append(("task", status))
        if result:
            self.result = result

    async def agent_status(self, role_key: str, status: str, *, peer_role: str | None = None) -> None:
        self.events.append(("agent", role_key, status, peer_role))

    async def agent_idle(self, role_key: str) -> None:
        self.events.append(("agent", role_key, "IDLE", None))

    def task_statuses(self) -> list[str]:
        return [e[1] for e in self.events if e[0] == "task"]
