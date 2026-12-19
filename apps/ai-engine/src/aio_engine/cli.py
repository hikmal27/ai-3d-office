"""aio-engine: check | run TASK_ID | worker."""

from __future__ import annotations

import argparse
import asyncio
import json
import logging
import signal
import sys

import httpx

from . import __version__
from .checkpoint import CheckpointError, open_checkpointer
from .config import load_settings
from .contract import load_contract
from .go_client import GoClient, GoError
from .providers import ModelSpec, ProviderFactory, ProviderUnavailable
from .runner import run_task
from .worker import run_worker


def _decision(args: argparse.Namespace) -> dict[str, bool] | None:
    d: dict[str, bool] = {}
    if args.approve_all:
        d["*"] = True
    if args.reject_all:
        d["*"] = False
    for sid in args.approve or []:
        d[sid] = True
    for sid in args.reject or []:
        d[sid] = False
    return d or None


async def cmd_check(_: argparse.Namespace) -> int:
    s = load_settings()
    ok = True
    print(f"aio-engine {__version__}")
    c = load_contract(s.contract_path)
    print(f"kontrak      : {len(c.task_statuses)} status tugas, {len(c.agent_statuses)} status agent")
    print(f"OpenAI       : {'kunci terisi' if s.openai_api_key.get_secret_value() else 'KUNCI KOSONG'}, model {s.openai_model}"
          + (f", base_url khusus" if s.openai_base_url else ""))
    print(f"Ollama       : {'aktif ' + s.ollama_base_url if s.ollama_enabled else 'nonaktif'} (fallback ke cloud: {s.fallback_to_cloud})")
    f = ProviderFactory(s)
    for label, spec in (("agent cloud", ModelSpec("openai", None, "cloud")), ("agent lokal", ModelSpec("ollama", "llama3.1:8b", "local"))):
        try:
            print(f"  {label:<11}→ {f.resolve(spec).label()}")
        except ProviderUnavailable as e:
            ok = False
            print(f"  {label:<11}→ TIDAK TERSEDIA: {e}")
    print(f"batas        : {s.llm_timeout_seconds:g} dtk/panggilan, {s.workflow_timeout_seconds:g} dtk/tugas, "
          f"{s.task_token_budget} token/tugas, {s.max_subtasks} subtask, {s.max_parallel} paralel")
    try:
        async with httpx.AsyncClient(timeout=5) as h:
            health = (await h.get(s.go_api_url.rstrip("/") + "/api/v1/health")).json()
        print(f"Go API       : {health.get('status')} (database {health.get('database')}, antrean {health.get('queue')})")
        go = GoClient(s.go_api_url, s.internal_service_token.get_secret_value())
        try:
            await go.get_task("00000000-0000-0000-0000-000000000000")
        except GoError as e:
            if e.code == "task_not_found":
                print("token layanan: diterima")
            else:
                ok = False
                print(f"token layanan: DITOLAK ({e.status} {e.code})")
        finally:
            await go.aclose()
    except (httpx.HTTPError, RuntimeError) as e:
        ok = False
        print(f"Go API       : TIDAK TERJANGKAU ({e})")
    try:
        async with open_checkpointer(s.database_url.get_secret_value(), s.checkpoint_schema) as cp:
            print(f"checkpoint   : {type(cp).__name__}" + (f" (schema {s.checkpoint_schema})" if s.database_url.get_secret_value() else " — hilang saat proses berhenti"))
    except CheckpointError as e:
        ok = False
        print(f"checkpoint   : GAGAL ({e})")
    return 0 if ok else 1


async def cmd_run(args: argparse.Namespace) -> int:
    s = load_settings()
    go = GoClient(s.go_api_url, s.internal_service_token.get_secret_value())
    try:
        async with open_checkpointer(s.database_url.get_secret_value(), s.checkpoint_schema) as cp:
            out = await run_task(args.task_id, settings=s, go=go, checkpointer=cp, decision=_decision(args))
    finally:
        await go.aclose()
    if args.json:
        print(json.dumps(out.__dict__, ensure_ascii=False, indent=2))
    else:
        print(f"tugas  : {out.task_id}\nstatus : {out.status}\nrun_id : {out.run_id}\ntoken  : ±{out.tokens}")
        for st in out.plan:
            deps = f" ← {', '.join(st['depends_on'])}" if st["depends_on"] else ""
            print(f"  {st['id']:<4} {st['agent']:<10} {st['title']}{deps}")
        for role, label in sorted(out.models.items()):
            print(f"model  : {role} = {label}")
        if out.approvals_needed:
            print("menunggu persetujuan:")
            for a in out.approvals_needed:
                print(f"  {a['id']} ({a['agent']}): {a['title']}")
            print(f"lanjutkan: aio-engine run {out.task_id} --approve <id> | --reject <id> | --approve-all")
        if out.error:
            print(f"galat  : {out.error}")
        if out.result:
            print("\n" + out.result)
    return 0 if out.status in ("COMPLETED", "BLOCKED") else 1


async def cmd_worker(args: argparse.Namespace) -> int:
    s = load_settings()
    stop = asyncio.Event()
    loop = asyncio.get_running_loop()
    for sig in (signal.SIGINT, signal.SIGTERM):
        loop.add_signal_handler(sig, stop.set)
    go = GoClient(s.go_api_url, s.internal_service_token.get_secret_value())
    try:
        async with open_checkpointer(s.database_url.get_secret_value(), s.checkpoint_schema) as cp:
            await run_worker(s, go, cp, stop, from_start=args.from_start)
    finally:
        await go.aclose()
    return 0


def main(argv: list[str] | None = None) -> int:
    p = argparse.ArgumentParser(prog="aio-engine", description="AI 3D Office — AI Engine (LangGraph)")
    p.add_argument("-v", "--verbose", action="store_true")
    sub = p.add_subparsers(dest="cmd", required=True)
    sub.add_parser("check", help="periksa konfigurasi, provider, Go API, dan checkpoint")
    r = sub.add_parser("run", help="kerjakan satu tugas (QUEUED), atau lanjutkan yang menunggu persetujuan")
    r.add_argument("task_id")
    r.add_argument("--approve", action="append", metavar="SUBTASK_ID")
    r.add_argument("--reject", action="append", metavar="SUBTASK_ID")
    r.add_argument("--approve-all", action="store_true")
    r.add_argument("--reject-all", action="store_true")
    r.add_argument("--json", action="store_true")
    w = sub.add_parser("worker", help="kerjakan tugas yang masuk antrean Redis dari Go")
    w.add_argument("--from-start", action="store_true", help="saat group pertama dibuat, proses juga pesan lama di stream")
    args = p.parse_args(argv)
    logging.basicConfig(level=logging.DEBUG if args.verbose else logging.INFO, format="%(asctime)s %(levelname)s %(name)s: %(message)s")
    for noisy in ("httpx", "httpcore", "openai"):
        logging.getLogger(noisy).setLevel(logging.WARNING)
    handler = {"check": cmd_check, "run": cmd_run, "worker": cmd_worker}[args.cmd]
    try:
        return asyncio.run(handler(args))
    except (RuntimeError, CheckpointError, GoError) as e:
        print(f"galat: {e}", file=sys.stderr)
        return 1


if __name__ == "__main__":
    sys.exit(main())
