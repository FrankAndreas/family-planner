"""Writes what Python makes at schema 0002, for the Go tests (run once; the results are committed).

    docker run --rm -v "$PWD":/src:ro -v "$PWD/backend-go/internal/db":/out python:3.15-slim sh -c \
      'pip install -q -r /src/backend/requirements.txt && cd /tmp && python -I /out/testdata/python-schema.py /out'

(-I ignores PYTHONPATH and the current folder, so the script adds the app's folder itself.)

- testdata/schema-0002.sql: one line per table and index, "type|name|tbl_name|sql" with the whitespace collapsed,
  sorted by type and name, then "alembic_version|0002".
- schema.sql: the statements as Alembic ran them, in creation order (the schema of a new database, and sqlc's input).
"""

import sqlite3
import sys
import tempfile

sys.path.insert(0, "/src/backend")

from sqlalchemy import create_engine  # noqa: E402

from app import database_setup  # noqa: E402

out = sys.argv[1]
with tempfile.TemporaryDirectory() as tmp:
    engine = create_engine(f"sqlite:///{tmp}/m.db")
    database_setup.setup(engine)
    engine.dispose()
    conn = sqlite3.connect(f"{tmp}/m.db")
    rows = conn.execute(
        "SELECT type, name, tbl_name, sql FROM sqlite_master WHERE name NOT LIKE 'sqlite\\_%' ESCAPE '\\' "
        "AND sql IS NOT NULL ORDER BY rowid"
    ).fetchall()
    version = conn.execute("SELECT version_num FROM alembic_version").fetchone()[0]
assert version == database_setup.HEAD == "0002", version

with open(f"{out}/testdata/schema-0002.sql", "w") as f:
    for typ, name, tbl, sql in sorted(rows, key=lambda r: (r[0], r[1])):
        f.write(f"{typ}|{name}|{tbl}|{' '.join(sql.split())}\n")
    f.write(f"alembic_version|{version}\n")
with open(f"{out}/schema.sql", "w") as f:
    f.write("-- The schema at version 0002, as the Alembic migrations of the Python backend left it: existing databases have\n")
    f.write("-- exactly this. A new database gets it, then the step to 0003 (db.go). Made by testdata/python-schema.py.\n")
    for typ, name, tbl, sql in rows:
        f.write(sql.rstrip() + ";\n")
