# AI Engine. Konfigurasi dibaca dari .env oleh aplikasi sendiri (tidak di-source shell:
# nilai berisi `$` akan rusak).
PY := .venv/bin/python

.PHONY: setup check test worker run

setup:
	python3 -m venv .venv
	$(PY) -m pip install -q --upgrade pip
	$(PY) -m pip install -q -e ".[dev]"

check:
	$(PY) -m aio_engine check

test:
	$(PY) -m pytest -q

worker:
	$(PY) -m aio_engine worker

# make run TASK=<uuid>
run:
	$(PY) -m aio_engine run $(TASK)
