#!/usr/bin/env bash
# Smoke test of deploy/docker-compose.yml: builds the image, installs it as
# docs/install.md says, checks what is reachable, and removes everything again.
# Needs Docker and free ports 18443, 8080, 80 and 443 (instead of the last three:
# HTTP_LISTEN, HTTP_PORT and HTTPS_PORT). It does not run where previewd is installed.
set -euo pipefail
cd "$(dirname "$0")/.."

[ -z "$(docker ps -aq --filter label=com.docker.compose.project=previewd)$(
  docker volume ls -q --filter label=com.docker.compose.project=previewd)" ] ||
  { echo "previewd is installed here" >&2; exit 1; }

demo="$PWD/test/integration/testdata/demo"
work="$(mktemp -d)"
export IMAGE=previewd:smoke-test
docker build --quiet --tag "$IMAGE" . >/dev/null
cp deploy/docker-compose.yml deploy/.env.example "$work/" # no other file is needed
cd "$work"
cleanup() {
  status=$?
  set +e
  for p in $(docker ps -a --format '{{.Label "com.docker.compose.project"}}' | grep ^smoke-test- | sort -u); do
    docker compose -p "$p" down --volumes --rmi local >/dev/null 2>&1
  done
  [ "$status" = 0 ] || docker compose --profile caddy --profile frpc logs --no-color --tail 40
  docker rm --force previewd-smoke-frps >/dev/null 2>&1
  docker compose stop guard >/dev/null 2>&1
  docker compose run --rm --no-deps guard remove >/dev/null 2>&1
  docker compose --profile caddy --profile frpc down --volumes >/dev/null 2>&1
  docker image rm "$IMAGE" >/dev/null 2>&1
  rm -rf "$work"
}
trap cleanup EXIT

fail() { echo "FAIL: $*" >&2; exit 1; }
listen="${HTTP_LISTEN:-127.0.0.1:8080}"
port="${HTTPS_PORT:-443}"
host=previewd.preview.localhost
api=/api/previews/Smoke/Test/1
expect() { [ "$2" = "$3" ] || fail "$1: got $2, want $3"; echo "ok: $1"; }
services() { docker compose ps --format '{{.Service}}' | sort | xargs; }
up() { docker compose up --detach --wait >up.log 2>&1 || { cat up.log >&2; return 1; }; }

echo "== behind another reverse proxy"
configure() { sed "s/^PREVIEWD_DOMAIN=.*/PREVIEWD_DOMAIN=preview.localhost/; s/^PREVIEWD_TOKEN=.*/PREVIEWD_TOKEN=$1/" .env.example >.env; }
configure ""
grep -q "PREVIEWD_TOKEN.*openssl" <<<"$(docker compose up --detach 2>&1 || true)" || fail "a missing token is not explained"
configure short
if up 2>/dev/null; then fail "the installation with a short token looks fine"; fi
grep -q "at least 32 characters" <<<"$(docker compose logs previewd)" || fail "a short token is not explained"
echo "ok: a server that does not start is reported"
token="$(openssl rand -hex 32)"
configure "$token"
up
expect "only previewd and the guard run" "$(services)" "guard previewd"

call() { # METHOD QUERY [CURL OPTIONS]
  curl -sS -m 60 -X "$1" -H "Authorization: Bearer $token" "${@:3}" "http://$listen$api$2"
}
expect "a wrong token is refused" "$(token=wrong call GET "")" "previewd: wrong token"
expect "there is no preview yet" "$(call GET "")" '{"status":"none"}'
console() { curl -sS -m 10 -o /dev/null -w '%{http_code} %{content_type}' "$@" "http://$listen$path"; }
expect "the console is there" "$(path=/ console)" "200 text/html; charset=utf-8"
expect "its scripts are there" "$(path=/console/app.js console)" "200 text/javascript; charset=utf-8"
expect "it shows nothing without the token" "$(path=/api/overview console)" "401 text/plain; charset=utf-8"
from_previews() { # URL
  docker run --rm --network previewd alpine:3 wget -T 5 -q -O- "$1" 2>&1 || true
}
grep -q "404 Not Found" <<<"$(from_previews http://previewd:8080/nothing)" || fail "previewd and the previews share no network"
echo "ok: previews and previewd share a network"
out="$(docker run --rm alpine:3 wget -T 5 -q -O- http://169.254.169.254/ 2>&1 || true)"
grep -q refused <<<"$out" || fail "metadata address is not blocked by the guard: $out"
echo "ok: containers cannot reach the metadata address"

BLOCK_CIDRS="169.254.0.0/16 192.0.2.0/24" docker compose up --detach --wait guard >/dev/null 2>&1
docker compose up --detach --wait guard >/dev/null 2>&1
rules() { docker compose exec -T guard sh -c 'iptables-nft -S PREVIEWD 2>/dev/null; iptables-legacy -S PREVIEWD 2>/dev/null'; }
grep -q 100.100.100.200 <<<"$(rules)" || fail "the guard lost a default range: $(rules)"
if grep -q 192.0.2.0 <<<"$(rules)"; then fail "a range removed from BLOCK_CIDRS is still blocked"; fi
echo "ok: the guard follows BLOCK_CIDRS"

echo "== a preview"
sha=1111111111111111111111111111111111111111
push() { # VERSION
  rm -rf "$work/src" && mkdir "$work/src" && cp -R "$demo" "$work/src/" && echo "$1" >"$work/src/demo/index.html"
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
echo "COMPOSE_PROFILES=caddy" >>.env
up
expect "Caddy runs too" "$(services)" "caddy guard previewd"
https() { # METHOD PATH [HOST]
  curl -sk -o /dev/null -m 10 -w '%{http_code}' -X "$1" --resolve "${3:-$host}:$port:127.0.0.1" "https://${3:-$host}:$port$2" || true
}
expect "Caddy forwards to previewd" "$(https GET "$api")" 401
expect "unknown hosts get no certificate" "$(https GET / pr-1-x.preview.localhost)" 000
host=push.example.localhost
printf '%s\n' "ACME_EMAIL=smoke@example.com" "SERVER_HOST=$host" >>.env
up
expect "Caddy follows a change of .env" "$(https GET "$api")" 401
grep -q smoke@example.com <<<"$(docker compose exec -T caddy cat /etc/caddy/Caddyfile)" || fail "Caddy does not know the address"

echo "== with a tunnel"
cat >frps.toml <<'EOF'
bindPort = 7000
auth.token = "a\"$b"
EOF
docker run --detach --name previewd-smoke-frps --network previewd-front --publish 127.0.0.1:18443:443 --volume "$work/frps.toml:/frps.toml:ro" \
  ghcr.io/fatedier/frps:v0.72.1 -c /frps.toml >/dev/null
tunnel() { docker exec previewd-smoke-frps wget -T 5 -S -q -O /dev/null "http://127.0.0.1:$1$api" 2>&1 | awk '/HTTP\// {print $2; exit}'; }
profiles() { sed -i.bak "s/^COMPOSE_PROFILES=.*/COMPOSE_PROFILES=$1/" .env; }
echo FRP_SERVER_ADDR=previewd-smoke-frps >>.env
profiles caddy,frpc
if up 2>/dev/null; then fail "a tunnel without its token looks fine"; fi
grep -q "token in login doesn't match" <<<"$(docker compose logs frpc)" || fail "a refused token is not explained"
echo "ok: a tunnel that does not connect is reported"
echo "FRP_TOKEN='a\"\$b'" >>.env
up
expect "it leads to Caddy" "$(tunnel 80) $(port=18443 https GET "$api")" "308 401"
docker compose rm --stop --force caddy >/dev/null 2>&1
profiles frpc
if up 2>/dev/null; then fail "a tunnel without a port looks fine"; fi
grep -q "FRP_REMOTE_PORT: is missing" <<<"$(docker compose logs frpc)" || fail "a missing port is not explained"
echo "FRP_REMOTE_PORT=18080" >>.env
up
expect "without Caddy it leads to previewd" "$(tunnel 18080)" 401
docker compose rm --stop --force frpc >/dev/null 2>&1
sed -i.bak /^COMPOSE_PROFILES=/d .env
up
expect "Caddy and the tunnel can be removed again" "$(services)" "guard previewd"
echo PASS
