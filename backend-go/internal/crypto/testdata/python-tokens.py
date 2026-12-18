"""Python's side of the encryption tests (run in Docker; the results are committed):

    docker run --rm -v "$PWD":/src:ro -v "$PWD/backend-go/internal/crypto/testdata":/out python:3.15-slim sh -c \
      'pip install -q -r /src/backend/requirements.txt && cd /tmp && python -I /out/python-tokens.py /out'

- python-tokens.jsonl: three tokens made by app.crypto.encrypt with the invented key in enc_key.
- go-tokens-opened.txt: the plain texts app.crypto.decrypt makes of the tokens in go-tokens.jsonl (made by Go).
"""

import json
import os
import sys

sys.path.insert(0, "/src/backend")

out = sys.argv[1]
os.environ["ENC_KEY_FILE"] = f"{out}/enc_key"

from app import crypto  # noqa: E402

plains = [
    "https://calendar.example.org/ical/invented-family/private-0123456789abcdef/basic.ics",
    json.dumps({"apple_id": "zoe.muster@example.org", "password": "abcd-efgh-ijkl-mnop"}),
    "Grüezi, Zoë! \u2603 \U0001f4c5",
]
with open(f"{out}/python-tokens.jsonl", "w") as f:
    for plain in plains:
        f.write(json.dumps({"token": crypto.encrypt(plain), "plain": plain}, ensure_ascii=False) + "\n")

try:
    go_tokens = [json.loads(line) for line in open(f"{out}/go-tokens.jsonl")]
except FileNotFoundError:
    go_tokens = []
with open(f"{out}/go-tokens-opened.txt", "w") as f:
    for entry in go_tokens:
        f.write(json.dumps(crypto.decrypt(entry["token"]), ensure_ascii=False) + "\n")
