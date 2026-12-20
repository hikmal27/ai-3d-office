"""Workflow penuh: supervisor → specialist paralel (dengan dependensi) → QA → hasil akhir,
dijalankan lewat runner terhadap Go tiruan dan model palsu."""

from __future__ import annotations

import asyncio
import os
import uuid

import pytest
from langgraph.checkpoint.memory import InMemorySaver

from aio_engine.go_client import GoClient
from aio_engine.runner import run_task


def fake_factory_with(settings, responder, delay=0.0, finish_reason=None):
    from aio_engine.llm import FakeChatModel
    from aio_engine.providers import ProviderFactory

    model = FakeChatModel(responder=responder, delay=delay, finish_reason=finish_reason)
    return ProviderFactory(settings.model_copy(update={"default_cloud_provider": "fake"}), builders={"fake": lambda m, s: model})


async def run(fake_go, factory, settings, saver, task_id, **kw):
    kw.setdefault("worker_id", "w1")
    go = GoClient("http://go.test", "t" * 40, transport=fake_go.transport())
    try:
        return await run_task(task_id, settings=settings, go=go, checkpointer=saver, factory=factory, **kw)
    finally:
        await go.aclose()


async def state_of(saver, task_id):
    cp = await saver.aget_tuple({"configurable": {"thread_id": f"task:{task_id}"}})
    return cp.checkpoint["channel_values"] if cp else {}


async def test_tiga_specialist_berkolaborasi(settings, fake_go, fake_factory, script):
    saver = InMemorySaver()
    tid = fake_go.add_task()
    out = await run(fake_go, fake_factory(), settings, saver, tid)

    assert out.status == "COMPLETED", out.error
    assert out.result == "HASIL AKHIR"
    assert fake_go.tasks[tid]["status"] == "COMPLETED"
    assert fake_go.tasks[tid]["result"] == "HASIL AKHIR"
    assert fake_go.task_log() == ["RUNNING", "IN_REVIEW", "COMPLETED"]

    # Hasil dikembalikan dengan run_id Go, dan transisi akhir membawa run_id yang sama.
    (go_run,) = fake_go.runs[tid]
    assert out.run_id == go_run["id"]
    assert [e for e in fake_go.log if e[0] == "task"][-1] == ("task", "COMPLETED", go_run["id"])

    # Supervisor ditunjuk sebagai penanggung jawab karena tugas belum punya.
    assert fake_go.tasks[tid]["assignee_agent_id"] == fake_go.agent_id("supervisor")

    results = (await state_of(saver, tid))["results"]
    assert results["s1"]["output"] == "hasil s1"
    assert results["s3"]["output"] == "hasil s3 memakai s1,s2"  # dependensi diteruskan

    worked = {e[1] for e in fake_go.log if e[0] == "agent" and e[2] == "WORKING"}
    assert {"research", "finance", "marketing", "supervisor"} <= worked
    # Marketing butuh hasil research: avatar berbicara dengan research dulu.
    assert ("agent", "marketing", "COMMUNICATING", fake_go.agent_id("research")) in fake_go.log
    assert ("agent", "qa", "REVIEWING", None) in fake_go.log
    assert all(a["status"] == "IDLE" for a in fake_go.agents.values())
    assert script.calls[0] == "plan" and script.calls[-2:] == ["qa", "final"]

    # Phase 4: artifact per langkah + laporan akhir, pesan antar-agent, kemajuan naik.
    assert set(fake_go.artifacts[tid]) == {"s1 — Riset pasar", "s2 — Hitung biaya", "s3 — Rencana kampanye", "Hasil akhir"}
    assert fake_go.artifacts[tid]["Hasil akhir"]["content"] == "HASIL AKHIR"
    msgs = [(m["from"], m["to"]) for m in fake_go.messages[tid]]
    assert ("supervisor", "marketing") in msgs  # delegasi
    assert ("research", "marketing") in msgs and ("finance", "marketing") in msgs  # serah terima hasil
    percents = [p for p, _ in fake_go.progress[tid] if p is not None]
    assert percents[0] == 10 and percents[-1] == 95 and max(percents) == 95
    assert fake_go.leases.get(tid) is None  # lease dilepas saat selesai


async def test_subtask_independen_berjalan_paralel(settings, fake_go, fake_factory, script):
    active = {"now": 0, "max": 0, "pairs": set()}

    async def slow(messages):
        active["now"] += 1
        active["max"] = max(active["max"], active["now"])
        await asyncio.sleep(0.2)
        active["now"] -= 1
        return script(messages)

    from aio_engine.llm import FakeChatModel
    from aio_engine.providers import ProviderFactory

    model = FakeChatModel(responder=slow)
    f = ProviderFactory(settings.model_copy(update={"default_cloud_provider": "fake"}), builders={"fake": lambda m, s: model})
    tid = fake_go.add_task()
    out = await run(fake_go, f, settings, InMemorySaver(), tid)
    assert out.status == "COMPLETED"
    assert active["max"] == 2  # s1 dan s2 bersamaan; s3 menunggu keduanya
    assert script.calls.index("s3") > max(script.calls.index("s1"), script.calls.index("s2"))


async def test_batas_paralel(settings, fake_go, fake_factory, script):
    script.plan = {"subtasks": [{"id": f"s{i}", "agent": "research", "title": "x", "instructions": "x", "depends_on": []} for i in range(5)]}
    active = {"now": 0, "max": 0}

    async def slow(messages):
        active["now"] += 1
        active["max"] = max(active["max"], active["now"])
        await asyncio.sleep(0.05)
        active["now"] -= 1
        return script(messages)

    from aio_engine.llm import FakeChatModel
    from aio_engine.providers import ProviderFactory

    s = settings.model_copy(update={"max_parallel": 2, "default_cloud_provider": "fake"})
    model = FakeChatModel(responder=slow)
    out = await run(fake_go, ProviderFactory(s, builders={"fake": lambda m, s: model}), s, InMemorySaver(), fake_go.add_task())
    assert out.status == "COMPLETED"
    assert active["max"] == 2


async def test_qa_meminta_revisi(settings, fake_go, fake_factory, script):
    script.reviews = [
        {"approved": False, "feedback": "riset kurang", "revise": ["s1"], "notes": {"s1": "tambah data"}},
        {"approved": True, "feedback": "ok", "revise": []},
    ]
    saver = InMemorySaver()
    tid = fake_go.add_task()
    out = await run(fake_go, fake_factory(), settings, saver, tid)
    assert out.status == "COMPLETED"
    assert fake_go.task_log() == ["RUNNING", "IN_REVIEW", "RUNNING", "IN_REVIEW", "COMPLETED"]
    # s1 diulang dengan catatan QA; s3 bergantung pada s1 jadi ikut diulang; s2 tidak.
    assert script.calls.count("s1") == 2 and script.calls.count("s3") == 2 and script.calls.count("s2") == 1
    results = (await state_of(saver, tid))["results"]
    assert results["s1"]["output"] == "hasil s1 (revisi)"
    # Revisi membuka run baru; hasil akhir tercatat pada run terakhir.
    assert len(fake_go.runs[tid]) == 2 and out.run_id == fake_go.runs[tid][-1]["id"]


async def test_revisi_dibatasi(settings, fake_go, fake_factory, script):
    script.reviews = [{"approved": False, "revise": ["s2"]}]  # selalu menolak
    out = await run(fake_go, fake_factory(), settings, InMemorySaver(), fake_go.add_task())
    assert out.status == "COMPLETED"
    assert script.calls.count("qa") == settings.max_revisions + 1


async def test_persetujuan_menghentikan_lalu_melanjutkan_dari_checkpoint(settings, fake_go, fake_factory, script):
    script.plan["subtasks"][1]["requires_approval"] = True
    saver = InMemorySaver()
    tid = fake_go.add_task()

    out = await run(fake_go, fake_factory(), settings, saver, tid)
    assert out.status == "BLOCKED"
    assert [a["id"] for a in out.approvals_needed] == ["s2"]
    assert fake_go.tasks[tid]["status"] == "BLOCKED"
    assert [(r["step_key"], r["agent"], r["status"]) for r in fake_go.approvals[tid]] == [("s2", "finance", "PENDING")]
    assert script.calls == ["plan"]  # belum ada specialist yang bekerja

    # Belum diputuskan: klaim ditolak Go, tidak ada yang dikerjakan.
    again = await run(fake_go, fake_factory(), settings, saver, tid, worker_id="w2")
    assert again.status == "SKIPPED" and again.error == "menunggu persetujuan" and script.calls == ["plan"]

    fake_go.decide(tid, "s2", False)  # admin menolak di panel tugas
    out = await run(fake_go, fake_factory(), settings, saver, tid, worker_id="w2")
    assert out.status == "COMPLETED", out.error
    assert "s2" not in script.calls  # ditolak → dilewati
    assert script.calls.count("plan") == 1  # rencana tidak disusun ulang
    results = (await state_of(saver, tid))["results"]
    assert results["s2"]["skipped"] is True
    assert fake_go.task_log() == ["RUNNING", "BLOCKED", "RUNNING", "IN_REVIEW", "COMPLETED"]
    assert len(fake_go.runs[tid]) == 1  # BLOCKED → RUNNING melanjutkan run yang sama


async def test_token_budget_habis_tugas_gagal(settings, fake_go, fake_factory):
    s = settings.model_copy(update={"task_token_budget": 60})
    tid = fake_go.add_task()
    out = await run(fake_go, fake_factory(), s, InMemorySaver(), tid)
    assert out.status == "FAILED" and "token budget" in out.error
    assert fake_go.tasks[tid]["status"] == "FAILED"
    assert fake_go.runs[tid][0]["status"] == "FAILED" and "token budget" in fake_go.runs[tid][0]["error"]
    assert all(a["status"] == "IDLE" for a in fake_go.agents.values())


async def test_batas_waktu_workflow(settings, fake_go, fake_factory):
    s = settings.model_copy(update={"workflow_timeout_seconds": 0.3})
    tid = fake_go.add_task()
    out = await run(fake_go, fake_factory(delay=0.2), s, InMemorySaver(), tid)
    assert out.status == "FAILED" and "batas waktu" in out.error
    assert fake_go.tasks[tid]["status"] == "FAILED"


async def test_dibatalkan_saat_berjalan_lewat_heartbeat(settings, fake_go, script):
    """Pengguna membatalkan; heartbeat membawa sinyalnya, workflow berhenti sebelum panggilan
    model berikutnya (cooperative stop)."""
    tid = fake_go.add_task()

    def cancel_on_s1(messages):
        text = script(messages)
        if script.calls[-1] == "s1":
            fake_go.tasks[tid]["status"] = "CANCELLED"
        return text

    s = settings.model_copy(update={"heartbeat_seconds": 0.05})
    out = await run(fake_go, fake_factory_with(s, cancel_on_s1, delay=0.15), s, InMemorySaver(), tid)
    assert out.status == "CANCELLED"
    # Berhenti di titik aman berikutnya: paling lambat satu panggilan model setelah dibatalkan
    # (selang heartbeat), tidak pernah sampai QA atau hasil akhir.
    assert "qa" not in script.calls and "final" not in script.calls
    assert fake_go.tasks[tid]["result"] is None
    assert all(a["status"] == "IDLE" for a in fake_go.agents.values())


async def test_lanjut_dari_checkpoint_setelah_proses_mati(settings, fake_go, script):
    from aio_engine.llm import FakeChatModel
    from aio_engine.providers import ProviderFactory

    s3_started = asyncio.Event()

    async def hang_once_on_s3(messages):
        text = script(messages)
        if script.calls[-1] == "s3" and not s3_started.is_set():
            s3_started.set()
            await asyncio.sleep(3600)  # "proses" dihentikan di sini
        return text

    model = FakeChatModel(responder=hang_once_on_s3)
    f = ProviderFactory(settings.model_copy(update={"default_cloud_provider": "fake"}), builders={"fake": lambda m, s: model})
    saver = InMemorySaver()
    tid = fake_go.add_task()
    first = asyncio.create_task(run(fake_go, f, settings, saver, tid))
    await asyncio.wait_for(s3_started.wait(), 5)
    first.cancel()
    with pytest.raises(asyncio.CancelledError):
        await first
    assert fake_go.tasks[tid]["status"] == "RUNNING"

    # Worker lain tidak boleh mengambil selama lease masih hidup…
    blocked = await run(fake_go, f, settings, saver, tid, worker_id="w2")
    assert blocked.status == "SKIPPED" and blocked.error == "sedang dikerjakan worker lain"
    # …tetapi boleh setelah lease kedaluwarsa (worker pertama dianggap mati).
    fake_go.expire_lease(tid)

    out = await run(fake_go, f, settings, saver, tid, worker_id="w2")
    assert out.status == "COMPLETED" and out.attempt == 2
    assert ("claim", "w2", "recover", 2) in fake_go.log
    # s1, s2, dan rencana tidak diulang: dilanjutkan dari checkpoint setelah gelombang pertama.
    assert script.calls.count("plan") == 1 and script.calls.count("s1") == 1 and script.calls.count("s2") == 1
    assert script.calls.count("s3") == 2


async def test_rencana_rusak_memakai_satu_langkah(settings, fake_go, fake_factory, script):
    script.plan = {"bukan": "rencana"}
    tid = fake_go.add_task(title="Hitung anggaran kantor")
    out = await run(fake_go, fake_factory(), settings, InMemorySaver(), tid)
    assert out.status == "COMPLETED"
    assert [(s["id"], s["agent"]) for s in out.plan] == [("s1", "finance")]


async def test_tugas_yang_tidak_antre_dilewati(settings, fake_go, fake_factory, script):
    tid = fake_go.add_task(status="COMPLETED")
    out = await run(fake_go, fake_factory(), settings, InMemorySaver(), tid)
    assert out.status == "SKIPPED" and script.calls == []


async def test_agent_tanpa_provider_tersedia_memakai_cadangan(settings, fake_go, script):
    """Agent di Go memakai Ollama, tetapi Ollama mati: dikerjakan provider cadangan."""
    from aio_engine.llm import FakeChatModel
    from aio_engine.providers import ProviderFactory

    for a in fake_go.agents.values():
        a.update(provider="ollama", model="llama3.1:8b", runtime="local")
    model = FakeChatModel(responder=script)
    f = ProviderFactory(settings.model_copy(update={"default_cloud_provider": "fake"}), builders={"fake": lambda m, s: model})
    out = await run(fake_go, f, settings, InMemorySaver(), fake_go.add_task())
    assert out.status == "COMPLETED"
    assert out.models["research"].startswith("fake:default (cadangan: Ollama dimatikan")


# ------------------------------------------- checkpoint PostgreSQL (opsional) --


@pytest.mark.skipif(not os.environ.get("TEST_DATABASE_URL"), reason="TEST_DATABASE_URL kosong")
async def test_checkpoint_postgres_bertahan_antar_proses(settings, fake_go, fake_factory, script):
    import psycopg

    from aio_engine.checkpoint import open_checkpointer

    url = os.environ["TEST_DATABASE_URL"]
    schema = f"aio_test_lg_{uuid.uuid4().hex[:10]}"
    script.plan["subtasks"][0]["requires_approval"] = True
    tid = fake_go.add_task()
    try:
        async with open_checkpointer(url, schema) as saver:
            out = await run(fake_go, fake_factory(), settings, saver, tid)
        assert out.status == "BLOCKED"
        # "Proses baru": koneksi dan objek checkpointer baru, state dibaca dari PostgreSQL.
        async with open_checkpointer(url, schema) as saver:
            fake_go.decide(tid, "s1", True)
            out = await run(fake_go, fake_factory(), settings, saver, tid, worker_id="w2")
        assert out.status == "COMPLETED", out.error
        assert script.calls.count("plan") == 1
    finally:
        async with await psycopg.AsyncConnection.connect(url, autocommit=True) as conn:
            await conn.execute(f'DROP SCHEMA IF EXISTS "{schema}" CASCADE')


# ------------------------------------------------------- Phase 4: idempotensi --


async def test_klaim_ganda_hanya_satu_yang_mengerjakan(settings, fake_go, fake_factory, script):
    """Dua worker menerima pesan untuk tugas yang sama (antrean at-least-once)."""
    saver = InMemorySaver()
    tid = fake_go.add_task()
    a, b = await asyncio.gather(
        run(fake_go, fake_factory(delay=0.05), settings, saver, tid, worker_id="w1"),
        run(fake_go, fake_factory(delay=0.05), settings, saver, tid, worker_id="w2"),
    )
    assert sorted([a.status, b.status]) == ["COMPLETED", "SKIPPED"]
    assert script.calls.count("plan") == 1 and script.calls.count("final") == 1
    assert len(fake_go.runs[tid]) == 1


class RateLimitError(Exception):
    """Bernama sama dengan galat openai: dianggap sementara."""


async def test_galat_sementara_diulang_dari_checkpoint(settings, fake_go, script):
    failed = {"n": 0}

    def flaky_s3(messages):
        text = script(messages)
        if script.calls[-1] == "s3" and failed["n"] == 0:
            failed["n"] += 1
            raise RateLimitError("429 terlalu banyak permintaan")
        return text

    saver = InMemorySaver()
    f = fake_factory_with(settings, flaky_s3)
    tid = fake_go.add_task()
    out = await run(fake_go, f, settings, saver, tid)
    assert out.status == "RETRY" and "RateLimitError" in out.error and out.attempt == 1
    assert fake_go.tasks[tid]["status"] == "RUNNING"  # belum FAILED
    assert tid not in fake_go.leases  # lease dilepas supaya bisa diklaim lagi
    assert ("release", "w1") in fake_go.log

    out = await run(fake_go, f, settings, saver, tid)
    assert out.status == "COMPLETED" and out.attempt == 2
    assert script.calls.count("plan") == 1 and script.calls.count("s1") == 1  # tidak diulang
    assert script.calls.count("s3") == 2


async def test_percobaan_habis_menjadi_failed(settings, fake_go, script):
    def always_down(messages):
        text = script(messages)
        if script.calls[-1] != "plan":
            raise RateLimitError("429")
        return text

    s = settings.model_copy(update={"max_attempts": 2})
    saver = InMemorySaver()
    f = fake_factory_with(s, always_down)
    tid = fake_go.add_task()
    assert (await run(fake_go, f, s, saver, tid)).status == "RETRY"
    out = await run(fake_go, f, s, saver, tid)
    assert out.status == "FAILED" and out.error.startswith("gagal setelah 2 percobaan")
    assert fake_go.tasks[tid]["status"] == "FAILED"


async def test_galat_permanen_tidak_diulang(settings, fake_go, fake_factory):
    s = settings.model_copy(update={"task_token_budget": 60})
    tid = fake_go.add_task()
    out = await run(fake_go, fake_factory(), s, InMemorySaver(), tid)
    assert out.status == "FAILED" and out.attempt == 1 and "token budget" in out.error
    assert not out.error.startswith("gagal setelah")


def _empty_final(script):
    def responder(messages):
        text = script(messages)
        return "" if script.calls[-1] == "final" else text

    return responder


async def test_jawaban_kosong_karena_batas_token_gagal_jelas(settings, fake_go, script):
    """Model reasoning bisa menghabiskan seluruh jatah keluaran untuk berpikir: teks kosong
    tidak boleh menjadi COMPLETED tanpa hasil, dan tidak diulang (setelannya yang salah)."""
    f = fake_factory_with(settings, _empty_final(script), finish_reason="length")
    tid = fake_go.add_task()
    out = await run(fake_go, f, settings, InMemorySaver(), tid)
    assert out.status == "FAILED" and out.attempt == 1
    assert "LLM_MAX_OUTPUT_TOKENS" in out.error and not out.error.startswith("gagal setelah")
    assert fake_go.tasks[tid]["status"] == "FAILED" and not fake_go.tasks[tid].get("result")


async def test_jawaban_kosong_tanpa_sebab_diulang(settings, fake_go, script):
    f = fake_factory_with(settings, _empty_final(script))
    tid = fake_go.add_task()
    out = await run(fake_go, f, settings, InMemorySaver(), tid)
    assert out.status == "RETRY" and "membalas kosong" in out.error
