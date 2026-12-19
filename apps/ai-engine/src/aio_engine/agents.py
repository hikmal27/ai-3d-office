"""Supervisor dan specialist agents: peran, prompt, dan pemetaan ke agent di Go.

Specialist adalah KEAHLIAN di workflow (research, developer, …). Agent adalah baris di
database Go (nama, role, model, meja). Satu specialist dikerjakan oleh agent Go yang
role-nya cocok; model yang dipakai adalah model agent itu.
"""

from __future__ import annotations

from dataclasses import dataclass


@dataclass(frozen=True)
class Specialist:
    key: str
    title: str
    # Role agent Go (contract.json agent_roles) yang boleh mengerjakan, urut prioritas.
    agent_roles: tuple[str, ...]
    # Untuk supervisor: kapan specialist ini dipilih.
    when: str
    system: str


_COMMON = (
    "Anda bagian dari tim AI di AI 3D Office. Jawab dalam bahasa yang sama dengan tugas. "
    "Kerjakan HANYA bagian Anda, ringkas dan konkret, tanpa basa-basi. Jangan mengarang "
    "fakta, angka, atau sumber: tandai asumsi dengan jelas."
)

SUPERVISOR = Specialist(
    key="supervisor",
    title="Supervisor",
    agent_roles=("orchestrator", "ceo"),
    when="",
    system=(
        "Anda Supervisor tim AI. Anda memecah tugas menjadi subtask untuk specialist, lalu "
        "menyusun hasil akhir dari pekerjaan mereka. " + _COMMON
    ),
)

SPECIALISTS: dict[str, Specialist] = {
    s.key: s
    for s in (
        Specialist(
            "research", "Research", ("researcher",),
            "mencari dan merangkum informasi, membandingkan opsi, analisis pasar/kompetitor",
            "Anda Research Agent: mengumpulkan, membandingkan, dan merangkum informasi. " + _COMMON,
        ),
        Specialist(
            "developer", "Developer", ("backend", "frontend", "devops"),
            "rancangan teknis, kode, arsitektur, integrasi, estimasi teknis",
            "Anda Developer Agent: rancangan teknis dan kode yang bisa dijalankan. " + _COMMON,
        ),
        Specialist(
            "marketing", "Marketing", ("marketing", "seo", "content", "affiliator"),
            "copywriting, positioning, kampanye, SEO, konten",
            "Anda Marketing Agent: positioning, copy, dan rencana kampanye. " + _COMMON,
        ),
        Specialist(
            "finance", "Finance", ("finance",),
            "anggaran, biaya, proyeksi, analisis keuangan",
            "Anda Finance Agent: anggaran, biaya, dan proyeksi. Tunjukkan perhitungan. " + _COMMON,
        ),
        Specialist(
            "pm", "Project Manager", ("manager",),
            "rencana kerja, jadwal, pembagian tugas, risiko proyek",
            "Anda Project Manager Agent: rencana, urutan kerja, tenggat, dan risiko. " + _COMMON,
        ),
    )
}

QA = Specialist(
    key="qa",
    title="QA",
    agent_roles=("qa",),
    when="",
    system=(
        "Anda QA Agent: memeriksa apakah hasil kerja tim menjawab tugas dengan benar, lengkap, "
        "dan konsisten. Anda tegas tetapi adil: minta revisi hanya untuk masalah nyata. " + _COMMON
    ),
)

ALL_ROLES: dict[str, Specialist] = {SUPERVISOR.key: SUPERVISOR, QA.key: QA, **SPECIALISTS}


def pick_agent(spec: Specialist, agents: list[dict]) -> dict | None:
    """Agent Go untuk specialist: role yang cocok (urut prioritas), lalu nama yang sama."""
    for role in spec.agent_roles:
        matches = [a for a in agents if a.get("role") == role]
        if matches:
            exact = [a for a in matches if a.get("name") == spec.key]
            return (exact or sorted(matches, key=lambda a: a.get("name", "")))[0]
    return None


def specialist_menu() -> str:
    return "\n".join(f"- {s.key}: {s.when}" for s in SPECIALISTS.values())
