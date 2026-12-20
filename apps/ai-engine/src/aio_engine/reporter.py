"""Reporter: cara workflow memberi tahu dunia luar apa yang sedang terjadi.

Workflow tidak tahu tentang Go atau HTTP. Ia memanggil reporter ("research mulai bekerja",
"tugas masuk review", "kemajuan 40%"), dan implementasinya yang memutuskan: GoReporter
mengirim ke /internal/v1 (avatar bergerak di kantor 3D), RecordingReporter mencatat untuk tes.

Laporan yang wajib berhasil (status tugas, permintaan persetujuan) menaikkan galat. Laporan
yang bersifat informatif (status avatar, kemajuan, pesan, artifact) tidak boleh menggagalkan
workflow: GoReporter mencatatnya ke log saja.
"""

from __future__ import annotations

from dataclasses import dataclass, field
from typing import Protocol


class TaskAborted(RuntimeError):
    """Tugas dibatalkan dari luar (mis. pengguna menekan Batalkan) saat workflow berjalan."""


class LeaseLost(RuntimeError):
    """Worker lain mengambil alih tugas (lease kita kedaluwarsa): berhenti tanpa melapor."""


class Reporter(Protocol):
    async def task_status(
        self, status: str, *, summary: str = "", reason: str = "", error: str = "", result: str = ""
    ) -> None: ...

    async def agent_status(self, role_key: str, status: str, *, peer_role: str | None = None) -> None: ...

    async def agent_idle(self, role_key: str) -> None: ...

    async def ensure_active(self) -> None:
        """Naikkan TaskAborted/LeaseLost bila tugas harus berhenti (cooperative stop)."""
        ...

    async def progress(self, percent: int | None, message: str, *, role_key: str | None = None) -> None: ...

    async def request_approval(self, steps: list[dict], reason: str) -> None:
        """steps: [{key, title, role}] — tugas menjadi BLOCKED sampai semuanya diputuskan."""
        ...

    async def artifact(self, kind: str, name: str, content: str, mime_type: str = "text/markdown") -> None: ...

    async def message(self, from_role: str, to_role: str | None, content: str) -> None: ...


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

    async def progress(self, percent: int | None, message: str, *, role_key: str | None = None) -> None:
        return None

    async def request_approval(self, steps: list[dict], reason: str) -> None:
        return None

    async def artifact(self, kind: str, name: str, content: str, mime_type: str = "text/markdown") -> None:
        return None

    async def message(self, from_role: str, to_role: str | None, content: str) -> None:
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

    async def progress(self, percent: int | None, message: str, *, role_key: str | None = None) -> None:
        self.events.append(("progress", percent, message))

    async def request_approval(self, steps: list[dict], reason: str) -> None:
        self.events.append(("task", "BLOCKED"))

    async def artifact(self, kind: str, name: str, content: str, mime_type: str = "text/markdown") -> None:
        self.events.append(("artifact", kind, name))

    async def message(self, from_role: str, to_role: str | None, content: str) -> None:
        self.events.append(("message", from_role, to_role, content))

    def task_statuses(self) -> list[str]:
        return [e[1] for e in self.events if e[0] == "task"]
