#!/usr/bin/env bash
# The memory both backends use, measured the same way: each in its runtime image, on fresh data, with the memory limit of
# docker-compose.yml (256m), at rest; during a sync of a big invented feed (scripts/big-feed.py: 3,000 events, a third of
# them repeating, about 5 MB), right after it, 30 s after it, and during a 62-day /api/events. The numbers are from
# /proc/<pid>/status of the container's one process (swap counts, so a process pushed out to swap doesn't look small: "in
# all" is VmRSS + VmSwap, "own" leaves out mapped files) and from `docker stats` (the container's cgroup, page cache
# included). The peak while a request runs is the highest of samples taken every 100 ms, and VmHWM (the process's own).
#   scripts/measure-memory.sh
# PYTHON_IMAGE, GO_IMAGE: images of backend/ and backend-go/ to use instead of building them; MEMORY_LIMIT: the containers'
# limit (default 256m, compose's); ONLY=go or ONLY=python: one of them. The Go backend runs with
# GOMEMLIMIT=64MiB, as compose sets it. Pass marks of the Go backend: at most 25 MiB at rest, at most 35 MiB 30 s after
# the sync, never over 64 MiB; the script says which it met.
#
# Everything is in a network that leads nowhere: the backend, and a "driver" (in the Python image) that is the family hub
# and serves the feed. They and the images built here are removed at the end; the feed, the key and the data are in a
# temporary folder, removed too. Nothing real is read.
set -euo pipefail

root="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
run="$$"
network="planner-memory-$run" driver="planner-memory-driver-$run" backend="planner-memory-backend-$run"
subnet="172.31.79" driver_ip="172.31.79.2" backend_ip="172.31.79.3"
built=()
tmp=""
cleanup() {
    docker rm -f "$driver" "$backend" >/dev/null 2>&1 || true
    docker network rm "$network" >/dev/null 2>&1 || true
    if [ ${#built[@]} -gt 0 ]; then docker rmi "${built[@]}" >/dev/null 2>&1 || true; fi
    if [ -n "$tmp" ]; then rm -rf "$tmp"; fi
}
trap cleanup EXIT
trap 'exit 130' INT TERM

if [ -z "${PYTHON_IMAGE:-}" ]; then
    PYTHON_IMAGE="planner-backend:memory-$run"
    built+=("$PYTHON_IMAGE")
    docker build -q -t "$PYTHON_IMAGE" "$root/backend" >/dev/null
fi
if [ -z "${GO_IMAGE:-}" ]; then
    GO_IMAGE="planner-backend-go:memory-$run"
    built+=("$GO_IMAGE")
    docker build -q -t "$GO_IMAGE" "$root/backend-go" >/dev/null
fi
tmp="$(mktemp -d)"
mkdir "$tmp/state"
head -c 32 /dev/urandom | base64 >"$tmp/enc_key"
uid="$(id -u):$(id -g)"
docker network create --internal --subnet "$subnet.0/24" "$network" >/dev/null
docker run -d --name "$driver" --network "$network" --ip "$driver_ip" --user "$uid" -v "$tmp:$tmp" -v "$root/scripts:/scripts:ro" \
    --sysctl net.ipv4.ip_unprivileged_port_start=0 -e TZ=Europe/Zurich --entrypoint sleep "$PYTHON_IMAGE" infinity >/dev/null
docker exec "$driver" python -I /scripts/big-feed.py "$tmp/big.ics"
docker exec "$driver" python -I /scripts/contract_session.py tls --state "$tmp/state"
docker exec -d "$driver" python -I /scripts/contract_session.py serve --state "$tmp/state" --ip "$driver_ip" --feed-file "$tmp/big.ics"
for _ in $(seq 40); do
    if docker exec "$driver" python -I -c "import urllib.request; urllib.request.urlopen('http://$driver_ip:8081/api/session', timeout=2)" 2>/dev/null; then break; fi
    sleep 0.5
done

pid="" peak=0
sample() {  # <kind>: the process's memory in KiB: in all (VmRSS + VmSwap), own (RssAnon + VmSwap), or the highest it was (VmHWM)
    awk -v kind="$1" '/^VmHWM:/ { hwm = $2 } /^VmRSS:/ { rss = $2 } /^RssAnon:/ { anon = $2 } /^VmSwap:/ { swap = $2 }
        END { print (kind == "all" ? rss + swap : kind == "own" ? anon + swap : hwm) }' "/proc/$pid/status"
}
mib() { awk -v k="$1" 'BEGIN { printf "%.1f", k / 1024 }'; }
stats() { docker stats --no-stream --format '{{.MemUsage}}' "$backend" | sed 's/ \/.*//'; }
report() {  # <when>
    printf '  %-34s %6s MiB in all, %6s MiB own, %6s MiB at most so far; docker stats %s\n' "$1" \
        "$(mib "$(sample all)")" "$(mib "$(sample own)")" "$(mib "$(sample hwm)")" "$(stats)"
}
request() {  # <method> <path> [body]: one request from the driver, with the process sampled while it runs
    local out="$tmp/request.out" args=(--target "$backend_ip:8000" --method "$1" --path "$2" --who Papa)
    if [ $# -ge 3 ]; then args+=(--body "$3"); fi
    docker exec "$driver" python -I /scripts/contract_session.py request --state "$tmp/state" "${args[@]}" >"$out" &
    local job=$! top=0 now
    while kill -0 "$job" 2>/dev/null; do
        now="$(sample all)"
        if [ "$now" -gt "$top" ]; then top="$now"; fi
        sleep 0.1
    done
    wait "$job" || echo "  (the request failed: $(cat "$out"); the container is $(docker inspect -f '{{.State.Status}}, OOM killed: {{.State.OOMKilled}}' "$backend"))" >&2
    peak="$top"
    echo "  $1 $2: $(cat "$out"); the most seen while it ran: $(mib "$top") MiB in all"
}

table=""
measure() {  # <title> <image> <option>...
    local title="$1" image="$2" _
    shift 2
    mkdir -m 777 "$tmp/data"
    docker run -d --name "$backend" --network "$network" --ip "$backend_ip" --user "$uid" -v "$tmp:$tmp" --memory "${MEMORY_LIMIT:-256m}" \
        --add-host feeds.example.org:"$driver_ip" \
        -e "DATABASE_URL=sqlite:///$tmp/data/planner.db" -e "DATA_DIR=$tmp/data" -e "ENC_KEY_FILE=$tmp/enc_key" \
        -e "HUB_URL=http://$driver_ip:8081" -e TZ=Europe/Zurich -e SYNC_DISABLED=1 "$@" "$image" >/dev/null
    for _ in $(seq 60); do
        if docker exec "$driver" python -I -c "import urllib.request; urllib.request.urlopen('http://$backend_ip:8000/health', timeout=2)" 2>/dev/null; then break; fi
        sleep 0.5
    done
    pid="$(docker inspect -f '{{.State.Pid}}' "$backend")"
    echo "$title"
    sleep 10
    report "at rest"
    local rest
    rest="$(sample all)"
    request POST /api/sources "{\"kind\": \"google_ical\", \"name\": \"Gross\", \"url\": \"http://feeds.example.org:8082/big.ics\"}"
    local during="$peak"
    report "right after the source was added"
    request POST /api/sources/1/sync
    local during_sync="$peak"
    report "right after a sync"
    sleep 30
    report "30 s after the sync"
    local after_all
    after_all="$(sample all)"
    local from to
    from="$(date +%F)"
    to="$(date -d "+62 days" +%F)"
    request GET "/api/events?from=$from&to=$to"
    local during_events="$peak"
    report "right after the 62-day /api/events"
    sleep 30
    report "30 s after that"
    table+="$(printf '%s|%s|%s|%s|%s|%s|%s|%s' "$title" "$(mib "$rest")" "$(mib "$during")" "$(mib "$during_sync")" \
        "$(mib "$after_all")" "$(mib "$during_events")" "$(mib "$(sample all)")" "$(mib "$(sample hwm)")")"$'\n'
    docker logs "$backend" 2>&1 | grep -ciE 'out of memory|oom|killed' | sed 's/^/  log lines about memory: /' || true
    if [ "$(docker inspect -f '{{.State.OOMKilled}}' "$backend")" != false ]; then echo "  KILLED for memory" >&2; fi
    docker rm -f "$backend" >/dev/null
    rm -rf "$tmp/data"
}

if [ "${ONLY:-}" != go ]; then measure "Python (uvicorn)" "$PYTHON_IMAGE"; fi
if [ "${ONLY:-}" != python ]; then measure "Go, GOMEMLIMIT=64MiB" "$GO_IMAGE" -e GOMEMLIMIT=64MiB; fi

echo
printf '%-24s %8s %12s %8s %12s %12s %12s %8s\n' "MiB in all (resident+swap)" "at rest" "adding it" "a sync" "30 s after" "62-day ev." "30 s after" "peak"
status=0
while IFS='|' read -r title rest a b c d e hwm; do
    [ -n "$title" ] || continue
    printf '%-26s %6s %12s %8s %12s %12s %12s %8s\n' "$title" "$rest" "$a" "$b" "$c" "$d" "$e" "$hwm"
    case "$title" in Go*)
        awk -v rest="$rest" -v after="$c" -v hwm="$hwm" -v a="$a" -v b="$b" -v d="$d" 'BEGIN {
            top = a; if (b > top) top = b; if (d > top) top = d; if (hwm > top) top = hwm
            printf "Go pass marks: at rest %s <= 25: %s; 30 s after the sync %s <= 35: %s; highest %s < 64: %s\n",
                rest, (rest <= 25 ? "pass" : "FAIL"), after, (after <= 35 ? "pass" : "FAIL"), top, (top < 64 ? "pass" : "FAIL")
            exit !(rest <= 25 && after <= 35 && top < 64) }' || status=1 ;;
    esac
done <<<"$table"
exit "$status"
