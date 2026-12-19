import json

from aio_engine.plan import extract_json, fallback_plan, parse_plan, parse_review


def plan(*subtasks) -> str:
    return json.dumps({"subtasks": list(subtasks)})


def st(id, agent="research", deps=(), **kw):
    return {"id": id, "agent": agent, "title": id, "instructions": "x", "depends_on": list(deps), **kw}


def test_extract_json_dari_teks_dan_fence():
    assert extract_json('ok ```json\n{"a": 1}\n``` selesai') == {"a": 1}
    assert extract_json('jawab: {"a": {"b": 2}} terima kasih') == {"a": {"b": 2}}
    assert extract_json("tidak ada json") is None
    assert extract_json("{rusak") is None


def test_rencana_valid():
    out, note = parse_plan(plan(st("s1"), st("s2", "finance"), st("s3", "marketing", ["s1", "s2"])), max_subtasks=6)
    assert [s["id"] for s in out] == ["s1", "s2", "s3"]
    assert out[2]["depends_on"] == ["s1", "s2"]
    assert note == ""


def test_specialist_tidak_dikenal_dan_dependensi_hilang_dibersihkan():
    out, note = parse_plan(plan(st("s1", "astronot"), st("s2", "developer", ["s1", "s9"])), max_subtasks=6)
    assert [s["id"] for s in out] == ["s2"]
    assert out[0]["depends_on"] == []
    assert "astronot" in note and "s9" in note or "s1" in note


def test_dipotong_ke_batas_dan_id_ganda():
    out, note = parse_plan(plan(st("a"), st("a"), st("b"), st("c")), max_subtasks=3)
    assert len(out) == 3
    assert len({s["id"] for s in out}) == 3
    assert "dipotong" in note


def test_dependensi_melingkar_ditolak():
    out, note = parse_plan(plan(st("s1", deps=["s2"]), st("s2", deps=["s1"])), max_subtasks=6)
    assert out is None and "melingkar" in note


def test_dependensi_ke_diri_sendiri_dibuang():
    out, _ = parse_plan(plan(st("s1", deps=["s1"])), max_subtasks=6)
    assert out[0]["depends_on"] == []


def test_bukan_json():
    out, note = parse_plan("maaf saya tidak bisa", max_subtasks=6)
    assert out is None and "bukan JSON" in note


def test_fallback_plan():
    (only,) = fallback_plan("judul", "", "developer")
    assert only["agent"] == "developer" and only["instructions"] == "judul" and only["depends_on"] == []


def test_review():
    ids = {"s1", "s2"}
    assert parse_review('{"approved": true, "revise": []}', ids)["approved"] is True
    r = parse_review('{"approved": false, "revise": ["s2", "s9"], "notes": {"s2": "kurang angka", "s9": "x"}}', ids)
    assert r == {"approved": False, "feedback": "", "revise": ["s2"], "notes": {"s2": "kurang angka"}}
    # Ditolak tanpa subtask yang bisa diperbaiki → diterima (tidak berputar tanpa akhir).
    assert parse_review('{"approved": false, "revise": ["s9"]}', ids)["approved"] is True
    assert parse_review("teks bebas", ids)["approved"] is True
