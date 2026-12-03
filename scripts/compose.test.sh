#!/usr/bin/env bash
# Checks gateway/docker-compose.yml without a Docker daemon (`docker compose config` only reads and renders it): it is its own project, holds the gateway and its stand-in
# upstreams (fakeapi and sim), its build and bind paths follow the file's own folder, the secure overlay needs real keys, and every setting the gateway reads is listed
# in the file. Needs the docker CLI with the compose plugin; without it the test says so and passes. Run it by hand: scripts/compose.test.sh
set -uo pipefail
cd "$(dirname "$0")/.."
command -v docker >/dev/null && docker compose version >/dev/null 2>&1 || { echo "docker compose is not available: nothing tested"; exit 0; }
fail=0
check() { if eval "$2"; then echo "  ok    $1"; else echo "  FAIL  $1"; fail=1; fi; }
tmp=$(mktemp -d); trap 'rm -rf "$tmp"' EXIT
py() { python3 -I -c "$1"; }

gw=$(docker compose -f gateway/docker-compose.yml --profile fake --profile sim config --format json 2>"$tmp/err") || { echo "  FAIL  the gateway file does not render:"; cat "$tmp/err"; exit 1; }
echo "$gw" >"$tmp/gw.json"

check "the file is its own project, with a stable name" \
  "py \"import json,sys;sys.exit(json.load(open('$tmp/gw.json'))['name']!='gfx-gateway')\""
check "it holds the gateway and its stand-in upstreams, fakeapi and sim, which reach one another by name inside it" \
  "py \"import json,sys;s=json.load(open('$tmp/gw.json'))['services'];sys.exit(sorted(s)!=['fakeapi','gateway','sim'])\""
check "the gateway publishes 8081 and keeps its cache in its own volume" \
  "py \"import json,sys;d=json.load(open('$tmp/gw.json'));g=d['services']['gateway'];sys.exit(not(any(p['published']=='8081' for p in g['ports']) and any(v['source']=='gateway-data' for v in g['volumes']) and 'gateway-data' in d['volumes']))\""
check "its build paths follow the file's own folder (gateway/, and the repository root for fakeapi and sim, whose images bake in fixtures/), and fakeapi and sim mount nothing: their data is in the image" \
  "py \"import json,sys,os;d=json.load(open('$tmp/gw.json'));s=d['services'];root=os.getcwd();ok=s['gateway']['build']['context']==root+'/gateway' and all(s[n]['build']['context']==root and s[n]['build']['dockerfile']==n+'/Dockerfile' and not s[n].get('volumes') for n in ('fakeapi','sim'));sys.exit(not ok)\""
check "the recording overlay mounts fixtures/ read-only over the baked ones in fakeapi (/app/fixtures) and sim (/fixtures)" \
  "docker compose -f gateway/docker-compose.yml -f gateway/docker-compose.recording.yml --profile fake --profile sim config --format json | py \"import json,sys,os;s=json.load(sys.stdin)['services'];root=os.getcwd();m=lambda n:[(v['source'],v['target'],v.get('read_only')) for v in s[n]['volumes']];sys.exit(not(m('fakeapi')==[(root+'/fixtures','/app/fixtures',True)] and m('sim')==[(root+'/fixtures','/fixtures',True)]))\"" 
check "the images of fakeapi and sim copy fixtures/ in (and the .dockerignore keeps the local recording, fixtures/live, out)" \
  "grep -q '^COPY fixtures /app/fixtures' fakeapi/Dockerfile && grep -q '^COPY fixtures /fixtures' sim/Dockerfile && grep -qx 'fixtures/live' .dockerignore"
check "its development keys are the defaults, and TAB's address is left to the gateway's own default" \
  "py \"import json,sys;e=json.load(open('$tmp/gw.json'))['services']['gateway']['environment'];sys.exit(not(e['GATEWAY_CLIENTS'].startswith('portal:dev-portal-key-00000,graphics:dev-graphics-key-0000') and e['TAB_URL']=='' and e['TAB_API_ROOT']==''))\""
check "its secure overlay refuses to start without both keys" \
  "out=\$(docker compose -f gateway/docker-compose.yml -f gateway/docker-compose.secure.yml config -q 2>&1); echo \"\$out\" | grep -q 'set GATEWAY_KEY'"
check "and takes the two keys without any development one" \
  "GATEWAY_KEY=aaaaaaaaaaaaaaaa GATEWAY_GRAPHICS_KEY=bbbbbbbbbbbbbbbb docker compose -f gateway/docker-compose.yml -f gateway/docker-compose.secure.yml config --format json | py \"import json,sys;e=json.load(sys.stdin)['services']['gateway']['environment']['GATEWAY_CLIENTS'];sys.exit(e!='portal:aaaaaaaaaaaaaaaa,graphics:bbbbbbbbbbbbbbbb:full')\""
# A setting the gateway reads (env("X", ...), envInt, os.Getenv in gateway/*.go) must be listed in its compose file, or the container never sees it and it silently stays empty
# (the keys the secure overlay sets are left out; the gateway's own test, TestComposeFileListsEverySetting, checks the ones this search does not see).
check "every setting the gateway reads is listed in gateway/docker-compose.yml" \
  "want=\$(grep -ohE '\\b(env[A-Za-z]*|os\\.Getenv)\\(\"[A-Z][A-Z_0-9]+\"' \$(ls gateway/*.go | grep -v _test.go) | grep -oE '\"[A-Z_0-9]+\"' | tr -d '\"' | sort -u | grep -vxE 'GATEWAY_ADDR|GATEWAY_DATA_DIR|GATEWAY_KEY'); have=\$(py \"import json;print('\\n'.join(json.load(open('$tmp/gw.json'))['services']['gateway']['environment']))\" | sort -u); missing=\$(comm -23 <(echo \"\$want\") <(echo \"\$have\")); [ -z \"\$missing\" ] || { echo \"    not in the compose file: \$missing\"; false; }"
check "every service restarts unless stopped" \
  "py \"import json,sys;bad=[n for n,x in json.load(open('$tmp/gw.json'))['services'].items() if x.get('restart')!='unless-stopped'];print(bad) if bad else None;sys.exit(bool(bad))\""
check "the gateway image carries the HTTP contract, and the folder has a VERSION and a DIGEST" \
  "grep -q '^COPY contract /app/contract' gateway/Dockerfile && [ -s gateway/contract/VERSION ] && [ -s gateway/contract/DIGEST ]"
check "the images of the gateway and the simulator carry a health check" \
  "grep -q '^HEALTHCHECK' gateway/Dockerfile && grep -q '^HEALTHCHECK' sim/Dockerfile"
exit $fail
