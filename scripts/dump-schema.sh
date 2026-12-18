#!/usr/bin/env bash
# A fresh database from each backend, in its runtime image, compared: Python's Alembic migrations (the reference, 0002) and
# the Go backend's own schema (0003, which differs from 0002 by no table, only by the version row). The comparison is of
# sqlite_master (every table, index and constraint, with its name and SQL, whitespace squashed), of each table's columns
# (name, type, not null, default, primary key) and of each table's foreign keys and indexes. Whatever differs is printed;
# the only difference allowed is alembic_version (0002 / 0003).
#   scripts/dump-schema.sh
# PYTHON_IMAGE, GO_IMAGE: images to use instead of building them. Nothing real is read: the databases are made in a
# temporary folder, in containers without a network.
set -euo pipefail

root="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
run="$$"
built=() tmp="" go_name="planner-schema-go-$run"
cleanup() {
    docker rm -f "$go_name" >/dev/null 2>&1 || true
    if [ ${#built[@]} -gt 0 ]; then docker rmi "${built[@]}" >/dev/null 2>&1 || true; fi
    if [ -n "$tmp" ]; then rm -rf "$tmp"; fi
}
trap cleanup EXIT
trap 'exit 130' INT TERM
if [ -z "${PYTHON_IMAGE:-}" ]; then
    PYTHON_IMAGE="planner-backend:schema-$run"
    built+=("$PYTHON_IMAGE")
    docker build -q -t "$PYTHON_IMAGE" "$root/backend" >/dev/null
fi
if [ -z "${GO_IMAGE:-}" ]; then
    GO_IMAGE="planner-backend-go:schema-$run"
    built+=("$GO_IMAGE")
    docker build -q -t "$GO_IMAGE" "$root/backend-go" >/dev/null
fi
tmp="$(mktemp -d)"
mkdir -m 777 "$tmp/python" "$tmp/go"
head -c 32 /dev/urandom | base64 >"$tmp/enc_key"
uid="$(id -u):$(id -g)"

docker run --rm --network none --user "$uid" -v "$tmp:$tmp" --entrypoint python "$PYTHON_IMAGE" -c "
from sqlalchemy import create_engine
from app import database_setup
database_setup.setup(create_engine('sqlite:///$tmp/python/planner.db'))
assert database_setup.HEAD == '0002', database_setup.HEAD"
docker run -d --name "$go_name" --network none --user "$uid" -v "$tmp:$tmp" -e "DATABASE_URL=sqlite:///$tmp/go/planner.db" \
    -e "DATA_DIR=$tmp/go" -e "ENC_KEY_FILE=$tmp/enc_key" -e SYNC_DISABLED=1 "$GO_IMAGE" >/dev/null
for _ in $(seq 60); do
    if [ -f "$tmp/go/planner.db" ] && docker run --rm --network none --user "$uid" -v "$tmp:$tmp" --entrypoint python "$PYTHON_IMAGE" -I -c "
import sqlite3, sys
try:
    sys.exit(sqlite3.connect('file:$tmp/go/planner.db?mode=ro', uri=True).execute('select version_num from alembic_version').fetchone()[0] != '0003')
except sqlite3.Error:
    sys.exit(1)" 2>/dev/null; then break; fi
    sleep 0.5
done
docker stop "$go_name" >/dev/null

docker run --rm -i --network none --user "$uid" -v "$tmp:$tmp" --entrypoint python "$PYTHON_IMAGE" -I - "$tmp/python/planner.db" "$tmp/go/planner.db" <<'PY'
import re
import sqlite3
import sys


def describe(path):
    connection = sqlite3.connect(f"file:{path}?mode=ro", uri=True)
    found = {}
    for kind, name, table, sql in connection.execute(
        "SELECT type, name, tbl_name, sql FROM sqlite_master WHERE name NOT LIKE 'sqlite\\_%' ESCAPE '\\' AND sql IS NOT NULL"
    ):
        found[f"{kind} {name}"] = (table, re.sub(r"\s+", " ", sql).strip())
    for (table,) in connection.execute("SELECT name FROM sqlite_master WHERE type = 'table' AND name NOT LIKE 'sqlite\\_%' ESCAPE '\\'"):
        found[f"columns {table}"] = tuple(connection.execute(f"PRAGMA table_info({table})"))
        found[f"foreign keys {table}"] = tuple(sorted(connection.execute(f"PRAGMA foreign_key_list({table})")))
        found[f"indexes {table}"] = tuple(sorted(
            (name, unique, origin) for _, name, unique, origin, _ in connection.execute(f"PRAGMA index_list({table})")
        ))
    version = connection.execute("SELECT version_num FROM alembic_version").fetchall()
    return found, version


python, python_version = describe(sys.argv[1])
go, go_version = describe(sys.argv[2])
differences = 0
for key in sorted(set(python) | set(go)):
    if python.get(key) != go.get(key):
        differences += 1
        print(f"DIFFERENT {key}\n   python: {python.get(key)}\n   go:     {go.get(key)}")
print(f"{len(python)} items in Python's database, {len(go)} in Go's; {differences} differences")
print(f"alembic_version: Python {python_version}, Go {go_version} (the only difference allowed)")
sys.exit(1 if differences or (python_version, go_version) != ([("0002",)], [("0003",)]) else 0)
PY
echo "schema ok"
