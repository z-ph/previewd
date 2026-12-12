#!/usr/bin/env bash
# Smoke test of deploy/: runs the installer on this machine, checks what is
# reachable, and removes everything again. Needs Docker and free ports 80 and
# 443 (or HTTP_PORT and HTTPS_PORT). It does not run where previewd is
# installed.
set -euo pipefail
cd "$(dirname "$0")/../deploy"

[ ! -e .env ] || { echo "deploy/.env exists: previewd is installed here" >&2; exit 1; }
[ -z "$(docker ps -aq --filter label=com.docker.compose.project=previewd)$(
  docker volume ls -q --filter label=com.docker.compose.project=previewd)" ] ||
  { echo "a compose project named previewd exists here" >&2; exit 1; }

caddyfile="$(mktemp)" # copy of the Caddyfile while a test changes it
cleanup() {
  status=$?
  set +e
  [ ! -s "$caddyfile" ] || cat "$caddyfile" >caddy/Caddyfile
  rm -f "$caddyfile"
  [ "$status" = 0 ] || docker compose logs --no-color --tail 40
  docker compose stop guard >/dev/null 2>&1
  docker compose run --rm --no-deps guard remove >/dev/null 2>&1
  docker compose down --volumes --rmi local >/dev/null 2>&1
  rm -f .env
}
trap cleanup EXIT

fail() { echo "FAIL: $*" >&2; exit 1; }
port="${HTTPS_PORT:-443}"
host=previewd.preview.localhost
# GitHub never sees this token: no repository of that name exists.
export PREVIEWD_DOMAIN=preview.localhost PREVIEWD_REPOS=previewd-smoke-test/none PREVIEWD_GITHUB_TOKEN=invalid \
  ACME_EMAIL=smoke@example.com CHECK_SECONDS=1 # the certificate is not publicly valid

./install.sh </dev/null
secret="$(grep ^PREVIEWD_WEBHOOK_SECRET= .env)"
[ "${#secret}" = 88 ] || fail "webhook secret is not 32 random bytes"
[ -z "$(find .env -perm -040 -o -perm -004)" ] || fail ".env is readable by others"

status() { # METHOD PATH [HOST]
  curl -sk -o /dev/null -m 10 -w '%{http_code}' -X "$1" --resolve "${3:-$host}:$port:127.0.0.1" "https://${3:-$host}:$port$2" || true
}
expect() { [ "$2" = "$3" ] || fail "$1: got $2, want $3"; echo "ok: $1"; }
expect "unsigned webhook is refused by previewd" "$(status POST /webhook)" 401
expect "nothing else is public on the webhook host" "$(status GET /healthz)" 404
expect "the internal API is not public" "$(status GET /api/previews)" 404
expect "unknown hosts get no certificate" "$(status GET / pr-1-x.preview.localhost)" 000

if out="$(docker run --rm alpine:3 wget -T 5 -q -O- http://169.254.169.254/ 2>&1)"; then
  fail "a container reached the metadata address"
fi
grep -q refused <<<"$out" || fail "metadata address is not blocked by the guard: $out"
echo "ok: containers cannot reach the metadata address"

before="$(docker compose ps -q | sort)"
./install.sh </dev/null >/dev/null 2>&1
expect "installing again changes no container" "$(docker compose ps -q | sort)" "$before"
expect "installing again keeps the secret" "$(grep ^PREVIEWD_WEBHOOK_SECRET= .env)" "$secret"
expect "installing again keeps it working" "$(status POST /webhook)" 401

BLOCK_CIDRS="169.254.0.0/16 192.0.2.0/24" docker compose up --detach --wait guard >/dev/null 2>&1
docker compose up --detach --wait guard >/dev/null 2>&1
rules() { docker compose exec -T guard sh -c 'iptables-nft -S PREVIEWD 2>/dev/null; iptables-legacy -S PREVIEWD 2>/dev/null'; }
grep -q 100.100.100.200 <<<"$(rules)" || fail "the guard lost a default range: $(rules)"
if grep -q 192.0.2.0 <<<"$(rules)"; then fail "a range removed from BLOCK_CIDRS is still blocked"; fi
echo "ok: the guard follows BLOCK_CIDRS"

cp caddy/Caddyfile "$caddyfile"
echo "nonsense {" >>caddy/Caddyfile
if ./install.sh </dev/null >/dev/null 2>&1; then fail "the installer accepted an invalid Caddyfile"; fi
expect "Caddy survives an invalid Caddyfile" "$(status POST /webhook)" 401
echo PASS
