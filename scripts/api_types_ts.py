"""Writes a TypeScript file that gives each answer a backend gave (state/types-<mode>-<backend>.json, written by the contract
check) the type the frontend declares for it (frontend/src/api.ts, settings/settingsApi.ts, hubAddress.ts). `tsc` then fails
where a field is missing, one more than declared is there (an object literal's excess property), or a value has another type.
Usage: api_types_ts.py <frontend/src folder as seen from the output file> <api.ts> <out.ts> <types.json>..."""

import json
import re
import sys

relative, api_ts, out = sys.argv[1:4]
source = open(api_ts).read()
# These two are not exported by the frontend: taken from its source, so a change there is a change here
occurrence = re.search(r"^type ApiOccurrence = \{.*?^\};?$|^type ApiOccurrence = \{.*?\};$", source, re.S | re.M)
calendar = re.search(r"^type ApiCalendar = .*?;$", source, re.M)
if occurrence is None or calendar is None:
    raise SystemExit("api.ts has no ApiOccurrence or ApiCalendar type any more: update this script")
lines = [
    f"import type {{ CalendarInfo }} from '{relative}/types'",
    f"import type {{ PublicConfig }} from '{relative}/api'",
    f"import type {{ HubLinks }} from '{relative}/hubAddress'",
    f"import type {{ Source, SourceCalendar, Person }} from '{relative}/settings/settingsApi'",
    "",
    occurrence.group(0),
    calendar.group(0),
    "",
]
count = 0
for path in sys.argv[4:]:
    for item in json.load(open(path)):
        lines.append(f"// {item['route']} ({path.rsplit('/', 1)[-1]})")
        lines.append(f"export const a{count}: {item['type']} = {json.dumps(item['body'], ensure_ascii=False)}")
        count += 1
open(out, "w").write("\n".join(lines) + "\n")
print(f"{count} answers written to {out}")
