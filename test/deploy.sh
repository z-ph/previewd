#!/usr/bin/env bash
# Smoke test of deploy/: runs the installer on this machine, checks what is
# reachable, and removes everything again. Needs Docker and free ports 8080, 80
# and 443 (or HTTP_LISTEN, HTTP_PORT and HTTPS_PORT). It does not run where
# previewd is installed.
set -euo pipefail
cd "$(dirname "$0")/../deploy"

[ ! -e .env ] || { echo "deploy/.env exists: previewd is installed here" >&2; exit 1; }
[ -z "$(docker ps -aq --filter label=com.docker.compose.project=previewd)$(
  docker volume ls -q --filter label=com.docker.compose.project=previewd)" ] ||
  { echo "a compose project named previewd exists here" >&2; exit 1; }

work="$(mktemp -d)"
caddyfile="$(mktemp)" # copy of the Caddyfile while a test changes it
cleanup() {
  status=$?
  set +e
  [ ! -s "$caddyfile" ] || cat "$caddyfile" >caddy/Caddyfile
  rm -rf "$caddyfile" "$work"
  for p in $(docker ps -a --format '{{.Label "com.docker.compose.project"}}' | grep ^smoke-test- | sort -u); do
    docker compose -p "$p" down --volumes --rmi local >/dev/null 2>&1
  done
  [ "$status" = 0 ] || docker compose --profile caddy logs --no-color --tail 40
  docker compose stop guard >/dev/null 2>&1
  docker compose run --rm --no-deps guard remove >/dev/null 2>&1
  docker compose --profile caddy down --volumes --rmi local >/dev/null 2>&1
  rm -f .env
}
trap cleanup EXIT

fail() { echo "FAIL: $*" >&2; exit 1; }
listen="${HTTP_LISTEN:-127.0.0.1:8080}"
port="${HTTPS_PORT:-443}"
host=previewd.preview.localhost
export PREVIEWD_DOMAIN=preview.localhost CHECK_SECONDS=1 # no certificate here is publicly valid
api=/api/previews/Smoke/Test/1
expect() { [ "$2" = "$3" ] || fail "$1: got $2, want $3"; echo "ok: $1"; }
services() { docker compose ps --format '{{.Service}}' | sort | xargs; }

echo "== behind another reverse proxy"
./install.sh </dev/null
token="$(sed -n s/^PREVIEWD_TOKEN=//p .env)"
[ "${#token}" = 64 ] || fail "the token is not 32 random bytes"
[ -z "$(find .env -perm -040 -o -perm -004)" ] || fail ".env is readable by others"
expect "only previewd and the guard run" "$(services)" "guard previewd"

call() { # METHOD QUERY [CURL OPTIONS]
  curl -sS -m 60 -X "$1" -H "Authorization: Bearer $token" "${@:3}" "http://$listen$api$2"
}
expect "a wrong token is refused" "$(token=wrong call GET "")" "previewd: wrong token"
expect "there is no preview yet" "$(call GET "")" '{"status":"none"}'
from_previews() { # URL
  docker run --rm --network previewd alpine:3 wget -T 5 -q -O- "$1" 2>&1 || true
}
grep -q "404 Not Found" <<<"$(from_previews http://previewd:8080/)" || fail "previewd and the previews share no network"
echo "ok: previews and previewd share a network"
out="$(docker run --rm alpine:3 wget -T 5 -q -O- http://169.254.169.254/ 2>&1 || true)"
grep -q refused <<<"$out" || fail "metadata address is not blocked by the guard: $out"
echo "ok: containers cannot reach the metadata address"

before="$(docker compose ps -q | sort)"
./install.sh </dev/null >/dev/null 2>&1
expect "installing again changes no container" "$(docker compose ps -q | sort)" "$before"
expect "installing again keeps the token" "$(sed -n s/^PREVIEWD_TOKEN=//p .env)" "$token"

BLOCK_CIDRS="169.254.0.0/16 192.0.2.0/24" docker compose up --detach --wait guard >/dev/null 2>&1
docker compose up --detach --wait guard >/dev/null 2>&1
rules() { docker compose exec -T guard sh -c 'iptables-nft -S PREVIEWD 2>/dev/null; iptables-legacy -S PREVIEWD 2>/dev/null'; }
grep -q 100.100.100.200 <<<"$(rules)" || fail "the guard lost a default range: $(rules)"
if grep -q 192.0.2.0 <<<"$(rules)"; then fail "a range removed from BLOCK_CIDRS is still blocked"; fi
echo "ok: the guard follows BLOCK_CIDRS"

echo "== a preview"
sha=1111111111111111111111111111111111111111
push() { # VERSION
  rm -rf "$work" && mkdir -p "$work/src" && cp -R ../test/integration/testdata/demo "$work/src/" && echo "$1" >"$work/src/demo/index.html"
  tar -czf "$work/src.tgz" -C "$work/src" demo
  call PUT "?sha=$sha" -T "$work/src.tgz"
}
settle() { # until the deployment ends
  for _ in $(seq 120); do
    state="$(call GET "")"
    case "$state" in *'"status":"deploying"'* | *'"status":"deleting"'*) sleep 1 ;; *) break ;; esac
  done
}
visit() { curl -s -m 10 -H "Host: $preview" "http://$listen/"; }
grep -q '"status":"deploying"' <<<"$(push one)" || fail "the push was not accepted"
settle
preview="$(sed -E 's|.*"url":"https://([^"]*)".*|\1|' <<<"$state")"
expect "it is deployed and reachable" "$state $(visit)" "{\"status\":\"ready\",\"sha\":\"$sha\",\"url\":\"https://$preview\"} one"
grep -q "smoke/test#1 *ready" <<<"$(docker compose exec -T previewd previewd ls)" || fail "previewd ls does not show it"
expect "only its own token can be used against it" "$(token=wrong call DELETE "")" "previewd: wrong token"
# shellcheck disable=SC2046 # one argument per container
docker kill $(docker ps -q --filter name=smoke-test-) >/dev/null # as after a restart of the machine
docker compose restart previewd >/dev/null 2>&1
for _ in $(seq 60); do [ "$(visit)" != one ] || break; sleep 1; done
expect "a stopped preview is repaired without a new push" "$(visit)" one
docker compose exec -T previewd previewd destroy 1 >/dev/null
settle
expect "it can be deleted on the machine" "$state" '{"status":"none"}'
[ -z "$(docker ps -aq --filter name=smoke-test-)$(docker volume ls -q --filter name=smoke-test-)" ] || fail "it left something behind"

echo "== with Caddy"
ACME_EMAIL=smoke@example.com ./install.sh --with-caddy </dev/null >/dev/null 2>&1
expect "Caddy runs too" "$(services)" "caddy guard previewd"
https() { # METHOD PATH [HOST]
  curl -sk -o /dev/null -m 10 -w '%{http_code}' -X "$1" --resolve "${3:-$host}:$port:127.0.0.1" "https://${3:-$host}:$port$2" || true
}
expect "Caddy forwards to previewd" "$(https GET "$api")" 401
expect "unknown hosts get no certificate" "$(https GET / pr-1-x.preview.localhost)" 000
before="$(docker compose ps -q | sort)"
./install.sh </dev/null >/dev/null 2>&1
expect "installing again keeps Caddy" "$(docker compose ps -q | sort)" "$before"

cp caddy/Caddyfile "$caddyfile"
echo "nonsense {" >>caddy/Caddyfile
if ./install.sh </dev/null >/dev/null 2>&1; then fail "the installer accepted an invalid Caddyfile"; fi
expect "Caddy survives an invalid Caddyfile" "$(https GET "$api")" 401
cat "$caddyfile" >caddy/Caddyfile

sed -i.bak '/^COMPOSE_PROFILES=/d' .env && rm .env.bak
./install.sh </dev/null >/dev/null 2>&1
expect "updating an older installation keeps Caddy" "$(services)" "caddy guard previewd"
sed -i.bak 's/^COMPOSE_PROFILES=.*/COMPOSE_PROFILES=/' .env && rm .env.bak
./install.sh </dev/null >/dev/null 2>&1
expect "Caddy can be removed again" "$(services)" "guard previewd"
echo PASS
