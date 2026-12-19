"""Membaca dan memvalidasi rencana (execution plan) dari supervisor, dan review dari QA.

Model diminta menjawab JSON, tetapi model (terutama lokal) kadang membungkusnya dengan
teks atau ```json. Parser ini toleran terhadap itu, lalu MEMVALIDASI isinya: specialist
harus dikenal, dependensi harus menunjuk subtask yang ada dan tidak boleh melingkar.
Rencana yang tidak bisa diperbaiki diganti satu subtask sederhana: workflow tetap jalan.
"""

from __future__ import annotations

import json
import re
from typing import Any

from .agents import SPECIALISTS


def extract_json(text: str) -> Any | None:
    """Objek JSON pertama di dalam teks, atau None."""
    fenced = re.search(r"```(?:json)?\s*(\{.*?\})\s*```", text, re.S)
    candidates = [fenced.group(1)] if fenced else []
    start = text.find("{")
    if start >= 0:
        depth = 0
        for i in range(start, len(text)):
            if text[i] == "{":
                depth += 1
            elif text[i] == "}":
                depth -= 1
                if depth == 0:
                    candidates.append(text[start : i + 1])
                    break
    for c in candidates:
        try:
            return json.loads(c)
        except json.JSONDecodeError:
            continue
    return None


def _has_cycle(subtasks: list[dict]) -> bool:
    deps = {s["id"]: set(s["depends_on"]) for s in subtasks}
    state: dict[str, int] = {}

    def visit(n: str) -> bool:
        if state.get(n) == 1:
            return True
        if state.get(n) == 2:
            return False
        state[n] = 1
        if any(visit(d) for d in deps.get(n, ())):
            return True
        state[n] = 2
        return False

    return any(visit(n) for n in deps)


def fallback_plan(task_title: str, task_description: str, specialist: str) -> list[dict]:
    return [
        {
            "id": "s1",
            "agent": specialist,
            "title": task_title[:120],
            "instructions": task_description or task_title,
            "depends_on": [],
            "requires_approval": False,
        }
    ]


def parse_plan(text: str, *, max_subtasks: int) -> tuple[list[dict] | None, str]:
    """(subtasks, catatan). subtasks None = rencana tidak bisa dipakai."""
    data = extract_json(text)
    if not isinstance(data, dict) or not isinstance(data.get("subtasks"), list):
        return None, "rencana supervisor bukan JSON {subtasks: [...]}"
    out: list[dict] = []
    notes: list[str] = []
    for i, raw in enumerate(data["subtasks"][:max_subtasks]):
        if not isinstance(raw, dict):
            continue
        agent = str(raw.get("agent", "")).strip().lower()
        if agent not in SPECIALISTS:
            notes.append(f"specialist tidak dikenal {agent!r} dilewati")
            continue
        sid = str(raw.get("id") or f"s{i + 1}").strip()[:20] or f"s{i + 1}"
        if any(s["id"] == sid for s in out):
            sid = f"{sid}-{i + 1}"
        deps = raw.get("depends_on") or []
        out.append(
            {
                "id": sid,
                "agent": agent,
                "title": str(raw.get("title") or sid)[:200],
                "instructions": str(raw.get("instructions") or raw.get("title") or "")[:4000],
                "depends_on": [str(d) for d in deps] if isinstance(deps, list) else [],
                "requires_approval": bool(raw.get("requires_approval", False)),
            }
        )
    if len(data["subtasks"]) > max_subtasks:
        notes.append(f"rencana dipotong ke {max_subtasks} subtask")
    ids = {s["id"] for s in out}
    for s in out:
        unknown = [d for d in s["depends_on"] if d not in ids]
        if unknown:
            notes.append(f"dependensi tidak dikenal {unknown} pada {s['id']} dihapus")
            s["depends_on"] = [d for d in s["depends_on"] if d in ids]
        s["depends_on"] = [d for d in dict.fromkeys(s["depends_on"]) if d != s["id"]]
    if not out:
        return None, "; ".join(notes) or "rencana kosong"
    if _has_cycle(out):
        return None, "dependensi melingkar"
    return out, "; ".join(notes)


def parse_review(text: str, valid_ids: set[str]) -> dict:
    """Review QA → {approved, feedback, revise: [id], notes: {id: str}}.

    Balasan yang tidak bisa dibaca dianggap DISETUJUI dengan catatan: QA yang rusak tidak
    boleh membuat tugas berputar tanpa akhir.
    """
    data = extract_json(text)
    if not isinstance(data, dict):
        return {"approved": True, "feedback": "review QA tidak terbaca; hasil diterima apa adanya", "revise": [], "notes": {}}
    revise = [str(r) for r in (data.get("revise") or []) if str(r) in valid_ids]
    notes = data.get("notes") if isinstance(data.get("notes"), dict) else {}
    approved = bool(data.get("approved", not revise))
    if not approved and not revise:
        # Ditolak tanpa menunjuk subtask: tidak ada yang bisa diperbaiki secara terarah.
        approved = True
    return {
        "approved": approved,
        "feedback": str(data.get("feedback") or "")[:2000],
        "revise": revise if not approved else [],
        "notes": {str(k): str(v)[:1000] for k, v in notes.items() if str(k) in valid_ids},
    }


def render_plan_prompt(title: str, description: str, menu: str, max_subtasks: int) -> str:
    return f"""Tugas:
JUDUL: {title}
DETAIL: {description or "-"}

Specialist yang tersedia:
{menu}

Susun rencana eksekusi. Aturan:
- Maksimal {max_subtasks} subtask; pakai sesedikit mungkin yang benar-benar perlu.
- Subtask yang tidak saling bergantung akan dikerjakan PARALEL; isi depends_on hanya bila
  subtask butuh hasil subtask lain.
- requires_approval: true hanya untuk langkah yang mengeluarkan uang, menghubungi pihak luar,
  atau mengubah sistem produksi.
- Jangan masukkan review/QA atau ringkasan akhir: itu sudah diurus terpisah.

Jawab HANYA JSON:
{{"subtasks": [{{"id": "s1", "agent": "research", "title": "...", "instructions": "...", "depends_on": [], "requires_approval": false}}]}}"""


def render_review_prompt(title: str, description: str, results: dict[str, dict], plan: list[dict]) -> str:
    parts = []
    for s in plan:
        r = results.get(s["id"], {})
        parts.append(f"### {s['id']} — {s['title']} ({s['agent']})\n{r.get('output', '(kosong)')}")
    body = "\n\n".join(parts)
    return f"""Tugas asli:
JUDUL: {title}
DETAIL: {description or "-"}

Hasil kerja tim:
{body}

Periksa apakah hasil di atas menjawab tugas dengan benar dan lengkap. Jawab HANYA JSON:
{{"approved": true, "feedback": "ringkasan penilaian", "revise": [], "notes": {{"s1": "catatan opsional"}}}}
Isi "revise" dengan id subtask yang WAJIB diperbaiki (approved=false), kosongkan bila layak."""
