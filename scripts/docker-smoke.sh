#!/usr/bin/env bash
# The first real run of the images: builds the gateway, the fake TAB API and the simulator, starts them and checks that each came up and answers. CI runs it on every
# pull request.
#
#   scripts/docker-smoke.sh            build, start, check, and take it all down again
#   KEEP_UP=1 scripts/docker-smoke.sh  leave it running at the end, to look at (then: scripts/docker-smoke.sh --down)
#
# It calls no outside API: the gateway is asked only for its health and status, and the stand-ins serve recorded data. It uses its own project name (sky-gw-smoke) and so its
# own volume, which it removes. It needs ports 8081, 8090 and 8095 free. Needs Docker with the compose plugin, and curl.
set -uo pipefail
cd "$(dirname "$0")/.."

DC=(docker compose -p sky-gw-smoke -f gateway/docker-compose.yml --profile fake --profile sim)
fail=0
result() { if [ "$2" -eq 0 ]; then echo "  ok    $1"; else echo "  FAIL  $1"; fail=1; fi; }
say() { echo; echo "== $*"; }
down() { "${DC[@]}" down -v --remove-orphans >/dev/null 2>&1; }
logs() { say "Logs (the last lines of each)"; "${DC[@]}" logs --tail 30 2>&1 | sed 's/^/  /'; "${DC[@]}" ps -a 2>&1 | sed 's/^/  /'; }
# Tries a command until it succeeds: name, tries, command...
until_ok() { local n=$2 i; shift 2; for i in $(seq 1 "$n"); do if "$@" >/dev/null 2>&1; then return 0; fi; sleep 2; done; return 1; }

# Asks a stand-in for its dates, follows the first date's meetings link (rewritten to the published port: the links name the container) and needs at least one meeting: the
# checked-in fixtures baked into the image are served. Port.
serves_meetings() {
  python3 -I - "$1" <<'PY'
import json, re, sys, urllib.request
port = sys.argv[1]
def get(u):
    return json.load(urllib.request.urlopen(re.sub(r'^https?://[^/]+', 'http://127.0.0.1:' + port, u), timeout=5))
dates = get('http://x/v1/tab-info-service/racing/dates/')
meetings = get(dates['dates'][0]['_links']['meetings'])
sys.exit(0 if meetings['meetings'] else 1)
PY
}

command -v docker >/dev/null && docker compose version >/dev/null 2>&1 || { echo "docker with the compose plugin is needed" >&2; exit 2; }
docker info >/dev/null 2>&1 || { echo "the Docker daemon does not answer" >&2; exit 2; }
if [ "${1:-}" = "--down" ]; then down; echo "the smoke test's containers and volume are removed"; exit 0; fi
[ $# -eq 0 ] || { echo "unknown option $1 (the only one is --down)" >&2; exit 2; }

for p in 8081 8090 8095; do
  if (exec 3<>"/dev/tcp/127.0.0.1/$p") 2>/dev/null; then echo "port $p is in use on this machine: the smoke test needs it free" >&2; exit 2; fi
done

# Everything else is the compose file's own defaults (the development keys).
unset GATEWAY_CLIENTS GATEWAY_KEY GATEWAY_GRAPHICS_KEY TAB_URL TAB_API_ROOT CACHE_ONLY
[ -n "${KEEP_UP:-}" ] || trap 'down' EXIT
down

say "Building the images"
"${DC[@]}" build; result "the gateway, fakeapi and sim images build" $?
if [ $fail -ne 0 ]; then exit 1; fi

say "The gateway"
"${DC[@]}" up -d --wait gateway; result "it starts and its health check passes" $?
[ "$(curl -fsS -m 3 http://127.0.0.1:8081/healthz 2>/dev/null)" = "ok" ]; result "it answers /healthz on port 8081" $?
curl -fsS -m 3 -H "x-gateway-key: dev-graphics-key-0000" http://127.0.0.1:8081/gateway/status >/dev/null 2>&1; result "it answers /gateway/status to the full key" $?
[ "$(curl -s -m 3 -o /dev/null -w '%{http_code}' http://127.0.0.1:8081/gateway/status)" = "403" ]; result "and refuses it without a key (403)" $?

say "The simulator"
"${DC[@]}" up -d --wait sim; result "it starts and its health check passes" $?
curl -fsS -m 3 http://127.0.0.1:8095/__sim/info >/dev/null 2>&1; result "it answers /__sim/info on port 8095" $?
serves_meetings 8095; result "it serves meetings from the fixtures baked into its image (nothing mounted)" $?

say "The fake TAB API"
"${DC[@]}" up -d fakeapi; result "it starts" $?
until_ok fakeapi 15 sh -c '[ "$(curl -s -m 3 -o /dev/null -w "%{http_code}" http://127.0.0.1:8090/)" != "000" ]'; result "its port (8090) answers HTTP" $?
until_ok fakeapi-data 15 serves_meetings 8090; result "it serves meetings from the fixtures baked into its image (nothing mounted)" $?
[ "$("${DC[@]}" ps --status running --format '{{.Service}}' 2>/dev/null | grep -c -x -e gateway -e sim -e fakeapi)" = "3" ]; result "all three are still running" $?

if [ $fail -ne 0 ]; then logs; exit 1; fi
echo; echo "all checks passed"
