#!/usr/bin/env bash
# The "no outside access" test (stage 2 of the gateway plan): the real gateway, run with every upstream pointed at the simulator and NO route to anywhere else, must
# answer every upstream it lists in /gateway/status from the simulator alone, through the one-hour scenario (SIM_WINDOW=60m).
#
#   scripts/no-outside.sh
#
# How "no outside access" is made true: the gateway and the simulator run in a network namespace (unshare -n) that has only the loopback interface, so a call to a real API
# (TAB, Sky, BetMakers, RAS) cannot connect: there is no route and no DNS. The test first proves that, by asking a real host from inside and needing the call to fail, then
# asks the gateway for one thing from each upstream it lists and needs a 200 with data in it and no error counted. An upstream the gateway lists that this script does not
# know fails the test: a new upstream needs a fake in sim/ (and a line here) before it can be used offline. It builds the two programs with Go and needs no Docker, and it
# uses ports 8081 and 8095 inside the namespace only, so nothing on the machine's own network is touched.
#
# Needs go, curl, python3 and unshare; unshare -rn (an unprivileged user namespace) or, failing that, sudo. Exit 2 when it cannot run, 1 on a failed check.
set -uo pipefail
cd "$(dirname "$0")/.."
ROOT=$(pwd)

if [ "${1:-}" != "--inside" ]; then
  for t in go curl python3 unshare; do command -v "$t" >/dev/null || { echo "$t is needed" >&2; exit 2; }; done
  BIN=$(mktemp -d)
  trap 'rm -rf "$BIN"' EXIT
  echo "== Building the gateway and the simulator"
  (cd gateway && go build -o "$BIN/gateway" .) || exit 1
  (cd sim && go build -o "$BIN/sim" .) || exit 1
  if unshare -rn true 2>/dev/null; then
    unshare -rn "$0" --inside "$BIN"
  elif command -v sudo >/dev/null && sudo -n unshare -n true 2>/dev/null; then
    sudo -n unshare -n "$0" --inside "$BIN"
  else
    echo "cannot make a network namespace here (unshare -rn and sudo unshare -n both refused)" >&2
    exit 2
  fi
  exit $?
fi

BIN=$2
fail=0
result() { if [ "$2" -eq 0 ]; then echo "  ok    $1"; else echo "  FAIL  $1"; fail=1; fi; }
say() { echo; echo "== $*"; }
WORK=$(mktemp -d)
pids=()
cleanup() { for p in "${pids[@]}"; do kill "$p" 2>/dev/null; done; rm -rf "$WORK"; }
trap cleanup EXIT

# The namespace starts with its loopback down, and there is no ip command everywhere: set the flag directly.
python3 -I - <<'PY' || { echo "cannot bring the loopback up" >&2; exit 2; }
import fcntl, socket, struct
s = socket.socket(socket.AF_INET, socket.SOCK_DGRAM)
req = struct.pack('16sH14s', b'lo', 0, b'')
flags = struct.unpack('16sH14s', fcntl.ioctl(s, 0x8913, req))[1]
fcntl.ioctl(s, 0x8914, struct.pack('16sH14s', b'lo', flags | 1, b''))
PY
# No proxy either: a proxy address would only be unreachable, but the test should not depend on that.
unset http_proxy https_proxy HTTP_PROXY HTTPS_PROXY ALL_PROXY all_proxy NO_PROXY no_proxy

say "The namespace has no outside access"
for host in https://api.beta.tab.com.au/ https://api.racingandsports.com/ https://silks.skyracing.com.au/ https://dns.google/; do
  ! curl -s -m 4 -o /dev/null "$host"; result "a real host cannot be reached: $host" $?
done
if [ $fail -ne 0 ]; then echo "the namespace is not closed: the rest of the test would prove nothing" >&2; exit 1; fi

say "Starting the simulator (SIM_WINDOW=60m) and the gateway, every upstream pointed at it"
SIM=http://127.0.0.1:8095
(cd "$ROOT/sim" && LISTEN=127.0.0.1:8095 SIM_PUBLIC_BASE=$SIM SIM_WINDOW=60m "$BIN/sim" >"$WORK/sim.log" 2>&1) &
pids+=($!)
GATEWAY_RECORD="$WORK/record" GATEWAY_RECORD_UPSTREAMS=tab \
  GATEWAY_ADDR=127.0.0.1:8081 GATEWAY_DATA_DIR="$WORK/data" GATEWAY_CLIENTS=graphics:no-outside-test-key-0001:full \
  TAB_URL=$SIM/v1/tab-info-service/racing/dates/ TIPS_FEED_URL="$SIM/ott-tips?limit=5000" DIGIAPI_URL=$SIM SKY_TRACKS_URL=$SIM/tracks/getskytracklist \
  SILKS_HOST_URL=$SIM RAS_URL=$SIM/ras/query RAS_TOKEN=DEMO BETMAKERS_URL=$SIM/betmakers/query BETMAKERS_TOKEN=DEMO-ALL \
  TAB_RPS=50 TIPS_FEED_RPS=50 DIGIAPI_RPS=50 DIGIAPI_INTERVAL_MS=1 SKY_TRACKS_RPS=50 SILKS_HOST_RPS=50 RAS_RPS=50 BETMAKERS_RPS=50 \
  "$BIN/gateway" >"$WORK/gateway.log" 2>&1 &
pids+=($!)
for _ in $(seq 1 40); do
  [ "$(curl -s -m 1 http://127.0.0.1:8081/healthz 2>/dev/null)" = ok ] && curl -s -m 1 $SIM/__sim/info >/dev/null 2>&1 && break
  sleep 0.5
done
[ "$(curl -s -m 2 http://127.0.0.1:8081/healthz 2>/dev/null)" = ok ]; result "the gateway is up" $?
curl -s -m 2 $SIM/__sim/info >/dev/null; result "the simulator is up" $?
if [ $fail -ne 0 ]; then echo "--- gateway"; tail -20 "$WORK/gateway.log"; echo "--- sim"; tail -20 "$WORK/sim.log"; exit 1; fi

say "Every upstream the gateway lists answers from the simulator"
python3 -I - <<'PY' || fail=1
import json, sys, time, urllib.error, urllib.parse, urllib.request

GW, SIM = 'http://127.0.0.1:8081', 'http://127.0.0.1:8095'
TAB = '/tab/v1/tab-info-service/racing/dates'
KEY = {'x-gateway-key': 'no-outside-test-key-0001'}
# The upstreams this test knows how to ask: a new one in /gateway/status fails the test until it has a fake and a line here.
EXPECT = {'tab', 'tipsfeed', 'digiapi', 'skytracks', 'silks', 'tabsilks', 'ras', 'betmakers'}
bad = 0

def ok(name, good, why=''):
    global bad
    print(('  ok    ' if good else '  FAIL  ') + name + ('' if good else ' (' + why + ')'))
    bad += 0 if good else 1

def get(base, path, headers=None, raw=False):
    req = urllib.request.Request(base + path, headers=headers or {})
    try:
        with urllib.request.urlopen(req, timeout=10) as r:
            body = r.read()
            return r.status, body if raw else json.loads(body)
    except urllib.error.HTTPError as e:
        return e.code, e.read().decode('utf-8', 'replace')[:200]
    except Exception as e:
        return 0, str(e)

def gw(path, force=False, raw=False):
    return get(GW, path, dict(KEY, **({'x-gateway-force': '1'} if force else {})), raw)

st, status = gw('/gateway/status')
ok('/gateway/status answers', st == 200 and isinstance(status, dict), str(st))
listed = set(status) if isinstance(status, dict) else set()
ok('it lists exactly the upstreams this test knows: ' + ', '.join(sorted(listed)), listed == EXPECT, 'unknown %s, missing %s' % (sorted(listed - EXPECT), sorted(EXPECT - listed)))

st, dates = gw(TAB + '/', force=True)
day = dates['dates'][0]['meetingDate'] if st == 200 and dates.get('dates') else None
ok('tab: the dates list', day is not None, str(st))
if day is None:
    sys.exit(1)

def meetings(force=True):
    st, m = gw(TAB + '/%s/meetings' % day, force=force)
    return m['meetings'] if st == 200 else None

m = meetings()
ok('tab: the day has meetings', bool(m), 'none')
ok('tab: every race is Normal before the hour starts', m and all(r['raceStatus'] == 'Normal' for x in m for r in x['races'] if r.get('raceNumber')))

st, fut = gw(TAB + '/futures/meetings?jurisdiction=NSW', force=True)
link = None
if st == 200:
    for x in fut.get('meetings', []):
        for r in x.get('races', []):
            link = link or r.get('_links', {}).get('self')
ok('tab: the futures markets are listed', link is not None, str(st))
if link:
    st, mk = gw(urllib.parse.urlsplit(link).path + '?' + urllib.parse.urlsplit(link).query, force=True)
    ok('tab: a futures market has runners with fixed prices, not a made-up race', st == 200 and mk.get('runners') and mk['runners'][0].get('fixedOdds'), str(st))

st, body = gw('/tipsfeed/ott-tips', force=True)
ok('tipsfeed: tips', st == 200 and body, str(st))

st, body = gw('/digiapi/meetings?date=%s&tabState=NSW&server=a' % day, force=True)
ok('digiapi: meetings', st == 200 and body, str((st, body)))

st, body = gw('/skytracks/list', force=True)
ok('skytracks: the track list has tracks', st == 200 and body.get('data'), str(st))

st, body = get(GW, '/silks/JC1.png', raw=True)
ok('silks: a Sky silk picture, no key', st == 200 and body[:4] == b'\x89PNG', str(st))
st, body = get(GW, '/silks/tab/NOOUTSIDE', raw=True)
ok('tabsilks: a TAB silk picture, no key', st == 200 and body[:4] == b'\x89PNG', str(st))

st, body = gw('/ras/meetings?date=%s' % day, force=True)
nodes = body.get('data', {}).get('meetings', {}).get('nodes') if st == 200 else None
ok('ras: meetings', bool(nodes), str(st))

st, body = gw('/betmakers/meetings?date=%s' % day, force=True)
ok('betmakers: meetings', st == 200 and body.get('data'), str(st))

print()
print('  the hour (the simulator\'s clock moved, every answer asked fresh)')
def counts():
    # "today" is the simulator's own: moving its clock can pass Sydney midnight, and the old date is then not served (a run that starts late in the evening there), so
    # the day is read again from the dates list each time
    st, dl = gw(TAB + '/', force=True)
    mm = None
    if st == 200 and dl.get('dates'):
        st, body = gw(TAB + '/%s/meetings' % dl['dates'][0]['meetingDate'], force=True)
        mm = body['meetings'] if st == 200 else None
    c = {}
    for x in mm or []:
        for r in x['races']:
            if r.get('raceNumber'):
                c[r['raceStatus']] = c.get(r['raceStatus'], 0) + 1
    return c
seen = []
for minutes in (10, 45, 70):
    req = urllib.request.Request(SIM + '/__sim/clock?offset=%2B' + str(minutes) + 'm', method='POST')
    urllib.request.urlopen(req, timeout=5).read()
    time.sleep(2.2)  # a forced refresh is not sent upstream sooner than 2 s after the last (gwMinRefetch)
    seen.append((minutes, counts()))
    print('        +%dm: %s' % (minutes, seen[-1][1]))
ok('some races have closed or paid by +10m, more by +45m', seen[0][1].get('Paying', 0) > 0 and seen[1][1].get('Paying', 0) > seen[0][1].get('Paying', 0))
ok('every race is paid by +70m', set(seen[2][1]) == {'Paying'})

st, status = gw('/gateway/status')
for name in sorted(EXPECT):
    s = status.get(name, {}) if isinstance(status, dict) else {}
    ok('%s: asked the simulator %d times, %d errors' % (name, s.get('upstreamRequests', 0), s.get('errors', -1)), s.get('upstreamRequests', 0) > 0 and s.get('errors', -1) == 0)
sys.exit(1 if bad else 0)
PY
result "the checks above" $((fail))
if [ $fail -eq 0 ]; then
  say "The gateway's recording replays (SIM_DATA is its folder; no fixtures, nothing made up)"
  ls "$WORK/record"/tab-*.jsonl.gz >/dev/null 2>&1; result "the gateway wrote a recording of TAB" $?
  mkdir "$WORK/nofixtures"
  (cd "$ROOT/sim" && LISTEN=127.0.0.1:8096 SIM_PUBLIC_BASE=http://127.0.0.1:8096 SIM_DATA="$WORK/record" SIM_FIXTURES="$WORK/nofixtures" SIM_GENERATE=false "$BIN/sim" >"$WORK/sim2.log" 2>&1) &
  pids+=($!)
  for _ in $(seq 1 20); do curl -s -m 1 http://127.0.0.1:8096/v1/tab-info-service/racing/dates/ >/dev/null 2>&1 && break; sleep 0.5; done
  python3 -I - <<'PY'
import json, sys, urllib.request
def get(u):
    return json.load(urllib.request.urlopen(u, timeout=10))
ok = True
def check(name, good, why=''):
    global ok
    print(('  ok    ' if good else '  FAIL  ') + name + ('' if good else ' (' + why + ')'))
    ok = ok and bool(good)
try:
    dates = get('http://127.0.0.1:8096/v1/tab-info-service/racing/dates/')
    link = dates['dates'][0]['_links']['meetings']
    check('the replaying sim lists the recorded dates, its links its own', link.startswith('http://127.0.0.1:8096/'), link)
    meetings = get(link)['meetings']
    races = [r for m in meetings for r in m['races']]
    check('and the recorded day has meetings and races', meetings and races, 'none')
    body = json.dumps(meetings)
    check('with no link left pointing at the sim that was recorded (8095)', '127.0.0.1:8095' not in body and 'api.beta.tab.com.au' not in body)
except Exception as e:
    check('the recording replays', False, str(e))
sys.exit(0 if ok else 1)
PY
  result "the recording the gateway wrote drives the simulator" $?
fi
if [ $fail -ne 0 ]; then
  echo; echo "--- gateway (last lines)"; tail -15 "$WORK/gateway.log"; echo "--- sim (last lines)"; tail -10 "$WORK/sim.log"
  exit 1
fi
echo; echo "no outside access: every upstream was answered by the simulator"
