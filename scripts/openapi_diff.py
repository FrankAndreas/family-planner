"""What the frontend could see of the two APIs' own descriptions: for every route (path and method) the parameters, the
request body and the success answers, reduced to what a type generator reads (types, properties, required, nullable, enum, array
items), FastAPI's against Huma's. Names of schemas, titles, descriptions, examples, enums, limits and formats are left out; a route FastAPI gives no response model has no answer to compare. The error
answers are not compared (FastAPI declares a 422, Huma a default).
Usage: openapi_diff.py <openapi-python.json> <openapi-go.json>"""

import json
import sys


def resolve(doc, schema):
    while isinstance(schema, dict) and "$ref" in schema:
        schema = doc["components"]["schemas"][schema["$ref"].rsplit("/", 1)[-1]]
    return schema


def shape(doc, schema, depth=0):
    schema = resolve(doc, schema)
    if schema is None or depth > 8:
        return "?"
    nullable = bool(schema.get("nullable"))
    options = []
    # anyOf [X, null] and type [X, null] are the same: X, nullable
    for option in schema.get("anyOf", []) + schema.get("oneOf", []):
        resolved = resolve(doc, option)
        if resolved.get("type") == "null":
            nullable = True
        else:
            options.append(shape(doc, option, depth + 1))
    kind = schema.get("type")
    kinds = set(kind) if isinstance(kind, list) else ({kind} if kind else set())
    if "null" in kinds:
        nullable = True
        kinds.discard("null")
    out = {}
    if len(options) == 1 and not kinds and "properties" not in schema:
        out = dict(options[0])
    elif options:
        out["either"] = sorted(json.dumps(o, sort_keys=True) for o in options)
    if kinds:
        out["type"] = sorted(kinds)
    if nullable:
        out["nullable"] = True
    if "properties" in schema:
        out["properties"] = {k: shape(doc, v, depth + 1) for k, v in sorted(schema["properties"].items())}
        out["required"] = sorted(schema.get("required", []))
    if "items" in schema:
        out["items"] = shape(doc, schema["items"], depth + 1)
    return out


def operations(doc):
    found = {}
    for path, methods in doc["paths"].items():
        for method, op in methods.items():
            if method not in ("get", "post", "put", "patch", "delete"):
                continue
            item = {
                "parameters": sorted(
                    (p["in"], p["name"], bool(p.get("required")), json.dumps(shape(doc, p.get("schema", {})), sort_keys=True))
                    for p in op.get("parameters", [])
                ),
            }
            body = (op.get("requestBody") or {}).get("content", {}).get("application/json", {}).get("schema")
            item["body"] = shape(doc, body) if body else None
            for status, response in sorted(op.get("responses", {}).items()):
                if status.startswith("2"):
                    content = response.get("content", {}).get("application/json", {}).get("schema")
                    item[f"answer {status}"] = shape(doc, content) if content else "no body"
            found[f"{method.upper()} {path}"] = item
    return found


python_doc, go_doc = (json.load(open(p)) for p in sys.argv[1:3])
python, go = operations(python_doc), operations(go_doc)
differences = 0


def compare(path, a, b):
    global differences
    if a == b:
        return
    if path.split(".")[-1].startswith("answer") and "no body" in (a, b):
        # FastAPI declares no response model for these routes: its description says nothing about the answer, the frontend's
        # types (checked against the answers themselves) do
        return
    if isinstance(a, dict) and isinstance(b, dict):
        for key in sorted(set(a) | set(b)):
            compare(f"{path}.{key}", a.get(key, "(missing)"), b.get(key, "(missing)"))
        return
    differences += 1
    print(f"DIFFERENT {path}\n   FastAPI: {json.dumps(a, sort_keys=True)[:300]}\n   Huma:    {json.dumps(b, sort_keys=True)[:300]}")


for route in sorted(set(python) | set(go)):
    if route not in python or route not in go:
        differences += 1
        print(f"DIFFERENT {route}: only in {'FastAPI' if route in python else 'Huma'}")
    else:
        compare(route, python[route], go[route])
print(f"{len(python)} routes in FastAPI's description, {len(go)} in Huma's: {differences} differences")
sys.exit(1 if differences else 0)
