#!/usr/bin/env bash
# The contract check of the Go backend: starts the Python backend (the reference) and the Go backend (its runtime image) on
# fresh data, runs the same API session against both and compares the answers (scripts/contract_session.py says how and
# what not). Then the data swap: the database Python wrote is opened by Go (0002 -> 0003), which must answer every read
# route the same as Python after one sync, with the same refusals. Then the hub's outage, Python on a database Go has
# moved to 0003 (it must refuse), and every route and every refusal met by both.
#   scripts/contract-check.sh
# PYTHON_IMAGE, GO_IMAGE: images of backend/ and backend-go/ to use instead of building them; KEEP: a folder to keep both
# backends' logs and the session's tables of answers in; PHASES=session: only the first phase (to try a deliberate fault).
#
# Everything runs in containers of a network that leads nowhere: the two backends, and a third, the driver (in the Python
# backend's image), which is the family hub, the Google feeds and iCloud's CalDAV (https, with a certificate authority
# made for this run), and which sends the requests. Names like caldav.icloud.com point to it (--add-host) and the backends
# trust only its authority (SSL_CERT_FILE). No port is published. Python's backend never leaves Docker either. The key
# and the data are in a temporary folder, removed at the end with the containers, the network and the images built here;
# backend/data and secrets/ are never touched.
set -euo pipefail

root="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
run="$$"
network="planner-contract-$run"
driver="planner-contract-driver-$run" python_name="planner-contract-py-$run" go_name="planner-contract-go-$run"
subnet="172.31.77" driver_ip="172.31.77.2" python_ip="172.31.77.3" go_ip="172.31.77.4"
built=()
tmp=""
cleanup() {
    docker rm -f "$driver" "$python_name" "$go_name" "$python_name-x" >/dev/null 2>&1 || true
    docker network rm "$network" >/dev/null 2>&1 || true
    if [ ${#built[@]} -gt 0 ]; then docker rmi "${built[@]}" >/dev/null 2>&1 || true; fi
    if [ -n "$tmp" ]; then
        if [ -n "${KEEP:-}" ]; then
            mkdir -p "$KEEP" && cp "$tmp"/*.log "$tmp"/state/*.tsv "$tmp"/state/*.json "$KEEP" 2>/dev/null || true
        fi
        rm -rf "$tmp"
    fi
}
trap cleanup EXIT
trap 'exit 130' INT TERM

if [ -z "${PYTHON_IMAGE:-}" ]; then
    PYTHON_IMAGE="planner-backend:contract-$run"
    built+=("$PYTHON_IMAGE")
    docker build -q -t "$PYTHON_IMAGE" "$root/backend" >/dev/null
fi
if [ -z "${GO_IMAGE:-}" ]; then
    GO_IMAGE="planner-backend-go:contract-$run"
    built+=("$GO_IMAGE")
    docker build -q -t "$GO_IMAGE" "$root/backend-go" >/dev/null
fi
tmp="$(mktemp -d)"
state="$tmp/state"
mkdir -p "$state"
head -c 32 /dev/urandom | base64 >"$tmp/enc_key"
docker network create --internal --subnet "$subnet.0/24" "$network" >/dev/null

uid="$(id -u):$(id -g)"
hosts=(--add-host "caldav.icloud.com:$driver_ip" --add-host "p42-caldav.icloud.com:$driver_ip"
    --add-host "calendar.example.org:$driver_ip" --add-host "feeds.example.org:$driver_ip")
# The driver: the stand-in servers (it needs port 443) and the session
docker run -d --name "$driver" --network "$network" --ip "$driver_ip" --user "$uid" -v "$tmp:$tmp" -v "$root/scripts:/scripts:ro" \
    --sysctl net.ipv4.ip_unprivileged_port_start=0 -e TZ=Europe/Zurich --entrypoint sleep "$PYTHON_IMAGE" infinity >/dev/null
session() {  # one mode, the driver's arguments after it; differences are kept for the end, anything else ends the check
    local code=0
    docker exec "$driver" python -I /scripts/contract_session.py "$@" --state "$state" --ip "$driver_ip" --key "$tmp/enc_key" || code=$?
    case "$code" in
        0) ;;
        3) status=1 ;;
        *) docker logs --tail 30 "$python_name" >&2 || true; docker logs --tail 30 "$go_name" >&2 || true; exit 1 ;;
    esac
}
session tls

settings=(DATABASE_URL= DATA_DIR= "ENC_KEY_FILE=$tmp/enc_key" "HUB_URL=http://$driver_ip:8081" HUB_PUBLIC_URL=https://home.local.example.org
    ALLOWED_HOSTS=kalender.local.example.org DEFAULT_LANGUAGE=de TZ=Europe/Zurich SYNC_DISABLED=1 "SSL_CERT_FILE=$state/ca.pem")
backend() {  # <name> <ip> <image> <data folder> [extra docker option]...: one backend in the network, on its own data
    local name="$1" ip="$2" image="$3" data="$4" options=() setting
    shift 4
    for setting in "${settings[@]}"; do
        case "$setting" in
            DATABASE_URL=) setting="DATABASE_URL=sqlite:///$data/planner.db" ;;
            DATA_DIR=) setting="DATA_DIR=$data" ;;
        esac
        options+=(-e "$setting")
    done
    docker run -d --name "$name" --network "$network" --ip "$ip" --user "$uid" -v "$tmp:$tmp" "${hosts[@]}" "${options[@]}" \
        --memory 256m "$@" "$image" >/dev/null
}
wait_for() {  # <container> <ip>
    local _
    for _ in $(seq 1 120); do
        if docker exec "$driver" python -I -c "import urllib.request,sys; urllib.request.urlopen('http://$2:8000/health', timeout=2)" 2>/dev/null; then return 0; fi
        sleep 0.5
    done
    echo "no answer from $1" >&2
    docker logs --tail 30 "$1" >&2 || true
    return 1
}
start_backends() {  # <Python's data folder> <Go's data folder>
    mkdir -p "$1" "$2"
    backend "$python_name" "$python_ip" "$PYTHON_IMAGE" "$1"
    backend "$go_name" "$go_ip" "$GO_IMAGE" "$2" -e GOMEMLIMIT=64MiB
    wait_for "$python_name" "$python_ip"
    wait_for "$go_name" "$go_ip"
}
stop_backends() {
    docker stop "$python_name" "$go_name" >/dev/null
    docker logs "$python_name" >>"$tmp/python.log" 2>&1
    docker logs "$go_name" >>"$tmp/go.log" 2>&1
    docker rm "$python_name" "$go_name" >/dev/null
}
targets=(--python "$python_ip:8000:$tmp/data-python" --go "$go_ip:8000:$tmp/data-go")

status=0
echo "== The same session against both, on fresh data"
start_backends "$tmp/data-python" "$tmp/data-go"
session session "${targets[@]}"
stop_backends
cp "$state/coverage-session.json" "$state/coverage-session.first.json"

if [ "${PHASES:-all}" = session ]; then
    if [ "$status" = 0 ]; then echo "contract ok (session only)"; else echo "contract check failed" >&2; fi
    exit "$status"
fi

echo "== The data swap: Go opens the database Python wrote (a copy of its folder); Python goes on with its own"
cp -a "$tmp/data-python" "$tmp/data-swap"
chmod -R u+w "$tmp/data-swap"
start_backends "$tmp/data-python" "$tmp/data-swap"
session swapped --python "$python_ip:8000:$tmp/data-python" --go "$go_ip:8000:$tmp/data-swap" --go-backups "$tmp/data-swap/backups"
stop_backends

echo "== Python on a database Go has moved to 0003: it must refuse"
cp -a "$tmp/data-swap" "$tmp/data-py-on-go"
code=0
docker run --rm --name "$python_name-x" --network "$network" --user "$uid" -v "$tmp:$tmp" "${hosts[@]}" \
    -e "DATABASE_URL=sqlite:///$tmp/data-py-on-go/planner.db" -e "DATA_DIR=$tmp/data-py-on-go" -e "ENC_KEY_FILE=$tmp/enc_key" \
    -e SYNC_DISABLED=1 "$PYTHON_IMAGE" >"$tmp/python-on-go.log" 2>&1 &
pid=$!
for _ in $(seq 1 40); do
    if ! kill -0 "$pid" 2>/dev/null; then break; fi
    sleep 0.5
done
if kill -0 "$pid" 2>/dev/null; then
    echo "  Python started on Go's database" >&2
    docker rm -f "$python_name-x" >/dev/null 2>&1 || true
    status=1
fi
wait "$pid" || code=$?
echo "  Python: exit status $code; the log says: $(grep -oiE "Can't locate revision[^']*'[0-9a-z]*'|CommandError: .*" "$tmp/python-on-go.log" | head -1)"
if [ "$code" = 0 ]; then status=1; fi

echo "== The hub is away, answers nonsense and comes back"
start_backends "$tmp/data-hubdown-python" "$tmp/data-hubdown-go"
session hubdown --python "$python_ip:8000:$tmp/data-hubdown-python" --go "$go_ip:8000:$tmp/data-hubdown-go"
stop_backends

echo "== Every route and every refusal met by both"
session coverage

echo "== What the logs say"
secrets=("feeds.example.org" "calendar.example.org" "$(printf 'abcd-efgh')" "new-password-1234" "familie@example.com" "$(cat "$tmp/enc_key")" "tok-Papa" "tok-Mia" "tok-Mama")
found=0
for log in "$tmp/python.log" "$tmp/go.log"; do
    for secret in "${secrets[@]}"; do
        if grep -qF -- "$secret" "$log"; then
            echo "A SECRET IN $(basename "$log"): $(grep -F -- "$secret" "$log" | head -1 | cut -c1-200)" >&2
            found=1
        fi
    done
    echo "$(basename "$log"): $(wc -l <"$log") lines, no feed address, password, Apple ID, key or hub token"
done
if [ "$found" = 1 ]; then status=1; fi
echo "The Go backend's warnings and errors (each once):"
grep -E ' (WARN|ERROR) |level=(WARN|ERROR)' "$tmp/go.log" | sed -E 's/^[0-9/ T:.+-]+//; s/^time=[^ ]+ //' | sort | uniq -c | sed 's/^/  /' | cut -c1-220 || true

if [ "$status" = 0 ]; then echo "contract ok"; else echo "contract check failed" >&2; fi
exit "$status"
