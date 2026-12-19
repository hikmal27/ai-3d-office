"""Kontrak bersama (status, transisi, role) dari contract.json.

File itu dibangkitkan dari TypeScript dan dibaca juga oleh Go, jadi ketiga service memakai
daftar yang sama. Jangan menyalin nilainya ke kode Python.
"""

from __future__ import annotations

import json
from dataclasses import dataclass
from functools import lru_cache
from pathlib import Path


@dataclass(frozen=True)
class Contract:
    agent_statuses: tuple[str, ...]
    agent_statuses_with_peer: tuple[str, ...]
    task_statuses: tuple[str, ...]
    terminal_task_statuses: tuple[str, ...]
    task_transitions: dict[str, tuple[str, ...]]
    agent_roles: tuple[str, ...]

    def can_transition(self, frm: str, to: str) -> bool:
        return to in self.task_transitions.get(frm, ())

    def is_terminal(self, status: str) -> bool:
        return status in self.terminal_task_statuses


@lru_cache(maxsize=4)
def load_contract(path: Path) -> Contract:
    try:
        d = json.loads(Path(path).read_text(encoding="utf-8"))
    except FileNotFoundError as e:
        raise RuntimeError(f"contract.json tidak ditemukan di {path} (npm run contract:export di apps/web)") from e
    return Contract(
        agent_statuses=tuple(d["agent_statuses"]),
        agent_statuses_with_peer=tuple(d["agent_statuses_with_peer"]),
        task_statuses=tuple(d["task_statuses"]),
        terminal_task_statuses=tuple(d["terminal_task_statuses"]),
        task_transitions={k: tuple(v) for k, v in d["task_transitions"].items()},
        agent_roles=tuple(d["agent_roles"]),
    )
