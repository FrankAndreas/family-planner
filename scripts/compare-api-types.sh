#!/usr/bin/env bash
# Holds the Go backend's API against the types the frontend declares. The frontend has no generated schema (its types are
# written by hand in src/api.ts, src/types.ts, src/settings/settingsApi.ts and src/hubAddress.ts), so "identical" is checked
# in two ways, from what the contract check kept (KEEP=<folder> scripts/contract-check.sh):
#   1. the answers each backend gave to the typed calls of the frontend (types-*-python.json, types-*-go.json) become a
#      TypeScript file where each is declared with the type the frontend gives it, and the frontend's own `tsc` checks it:
#      no field missing, no field more than declared, no other type of value, from either backend.
#   2. the two backends' own descriptions (openapi-python.json from FastAPI, openapi-go.json from Huma, as `planner openapi`
#      writes it) are reduced to routes, parameters, bodies, types, required and nullable, and compared (scripts/openapi_diff.py).
# Python runs in Docker (the python image of the check, PYTHON_IMAGE, default python:3.15-slim: the scripts use the standard
# library only); the frontend's tsc is the one in frontend/node_modules.
#   KEEP=/some/folder scripts/contract-check.sh; scripts/compare-api-types.sh /some/folder
set -euo pipefail
root="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
folder="$(cd "${1:?usage: $0 <the KEEP folder of the contract check>}" && pwd)"
image="${PYTHON_IMAGE:-python:3.15-slim}"
tmp="$(mktemp -d "$root/frontend/.api-types.XXXXXX")"
trap 'rm -rf "$tmp"' EXIT
py() { docker run --rm --network none --user "$(id -u):$(id -g)" -v "$root/scripts:/scripts:ro" -v "$folder:/keep:ro" -v "$tmp:/out" "$image" python -I "$@"; }
status=0
printf '%s\n' '{ "extends": "../tsconfig.app.json", "compilerOptions": { "noUnusedLocals": false, "tsBuildInfoFile": null }, "include": ["./*.ts"] }' >"$tmp/tsconfig.json"
for side in python go; do
    files=()
    for file in "$folder"/types-*-"$side".json; do files+=("/keep/$(basename "$file")"); done
    py /scripts/api_types_ts.py ../src /scripts/../../frontend/src/api.ts /out/"$side".ts "${files[@]}" 2>/dev/null \
        || docker run --rm --network none --user "$(id -u):$(id -g)" -v "$root:/repo:ro" -v "$folder:/keep:ro" -v "$tmp:/out" "$image" \
            python -I /repo/scripts/api_types_ts.py ../src /repo/frontend/src/api.ts /out/"$side".ts "${files[@]}"
done
# The reference (Python) doesn't fit the frontend's types in every detail either (the frontend's `Person & { role }` for /api/me
# wants a colour the backend never sent; an event carries a `uid` the frontend's type doesn't declare). So the check is: the
# errors tsc finds in Go's answers are exactly the errors it finds in Python's, no more and no other.
(cd "$root/frontend" && npx --no-install tsc --noEmit -p "$tmp/tsconfig.json" || true) >"$tmp/tsc.out"
for side in python go; do
    sed -nE "s#^[^ ]*/$side\.ts\(([0-9]+),[0-9]+\): (.*)#\2#p" "$tmp/tsc.out" | sort | uniq -c >"$tmp/$side.errors"
done
echo "tsc: $(grep -c "python.ts" "$tmp/tsc.out" || true) lines about Python's answers, $(grep -c "go.ts" "$tmp/tsc.out" || true) about Go's"
sed 's/^ *[0-9]* //' "$tmp/python.errors" | sort -u | sed 's/^/  both: /' | cut -c1-200
if diff <(cat "$tmp/python.errors") <(cat "$tmp/go.errors") >/dev/null; then
    echo "Go's answers fit the frontend's types exactly as Python's do (the same errors, the same number of times)."
else
    echo "Go's answers differ from Python's in how they fit the frontend's types:" >&2
    diff "$tmp/python.errors" "$tmp/go.errors" >&2 || true
    status=1
fi
docker run --rm --network none --user "$(id -u):$(id -g)" -v "$root/scripts:/scripts:ro" -v "$folder:/keep:ro" "$image" \
    python -I /scripts/openapi_diff.py /keep/openapi-python.json /keep/openapi-go.json || status=1
exit "$status"
