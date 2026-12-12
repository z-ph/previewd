#!/usr/bin/env bash
# Installs previewd on this machine, or updates it to the checked-out version.
#
#   git clone https://github.com/z-ph/previewd && cd previewd
#   ./deploy/install.sh                # behind your own reverse proxy
#   ./deploy/install.sh --with-caddy   # this machine has none yet
#
# It asks for the settings that deploy/.env does not have yet, builds the
# image and starts everything. Running it again is safe.
set -euo pipefail
cd "$(dirname "$0")"

die() { echo "install: $*" >&2; exit 1; }
warn() { echo "warning: $*" >&2; }

[ "$#" = 0 ] || [ "$*" = --with-caddy ] || die "unknown arguments: $* (only --with-caddy exists)"
command -v docker >/dev/null || die "Docker is not installed, see https://docs.docker.com/engine/install/"
docker info >/dev/null 2>&1 || die "cannot talk to the Docker daemon. Is it running, and may you use it (try sudo)?"
docker compose version >/dev/null 2>&1 || die "the Docker Compose plugin is not installed"

umask 077
touch .env
chmod 600 .env
setting() { sed -n "s/^$1=//p" .env | tail -n 1 | sed -E "s/^([\"'])(.*)\1\$/\2/"; }
save() { # NAME VALUE
  local rest
  rest="$(grep -v "^$1=" .env || true)"
  printf '%s\n' "${rest:+$rest$'\n'}$1=$2" >.env
}
ask() { # NAME QUESTION [DEFAULT]
  [ -n "$(setting "$1")" ] && return
  local value="${!1:-}"
  if [ -z "$value" ] && [ -t 0 ]; then
    if [ "$1" = PREVIEWD_GITHUB_TOKEN ]; then
      read -rsp "$2: " value && echo
    else
      read -rp "$2${3:+ [$3]}: " value
    fi
  fi
  value="${value:-${3:-}}"
  [ -n "$value" ] || die "$1 is required: put it in deploy/.env or in the environment"
  save "$1" "$value"
}

ask PREVIEWD_DOMAIN "Domain for previews, e.g. preview.example.com"
domain="$(setting PREVIEWD_DOMAIN)"
ask PREVIEWD_REPOS "GitHub repositories, comma-separated owner/name"
ask PREVIEWD_GITHUB_TOKEN "GitHub token (Contents read, Issues and Pull requests read/write)"
ask WEBHOOK_HOST "Host that receives GitHub webhooks" "previewd.$domain"
[ -n "$(setting PREVIEWD_WEBHOOK_SECRET)" ] ||
  save PREVIEWD_WEBHOOK_SECRET "$(od -An -N32 -tx1 /dev/urandom | tr -d ' \n')"

# Compose reads COMPOSE_PROFILES from .env. An address for certificates without
# it is from a version that always installed Caddy.
if [ "${1:-}" = --with-caddy ] || { [ -n "$(setting ACME_EMAIL)" ] && ! grep -q '^COMPOSE_PROFILES=' .env; }; then
  ask ACME_EMAIL "Email address for the certificate authority"
  save COMPOSE_PROFILES caddy
fi
unset COMPOSE_PROFILES
caddy=
if [ "$(setting COMPOSE_PROFILES)" = caddy ]; then
  caddy=yes
  ask ACME_EMAIL "Email address for the certificate authority" # .env may be written by hand
fi

VERSION="$(git -C .. describe --tags --always --dirty 2>/dev/null || echo unknown)"
export VERSION
# Their timestamps would make every build a new image and restart previewd.
export BUILDX_NO_DEFAULT_ATTESTATIONS=1
# Before anything else starts: its ports may be needed.
[ -n "$caddy" ] || docker compose --profile caddy rm --stop --force caddy
docker compose up --detach --build --wait --remove-orphans
if [ -n "$caddy" ]; then
  docker compose exec -T caddy caddy reload --config /etc/caddy/Caddyfile ||
    die "deploy/caddy/Caddyfile is not valid. Caddy still runs with the previous one."
fi

listen="${HTTP_LISTEN:-$(setting HTTP_LISTEN)}"
webhook="https://$(setting WEBHOOK_HOST)/webhook"
echo
echo "previewd $VERSION is running. Checking $webhook${caddy:+ (the first certificate can take two minutes)} ..."
# An unsigned request must be refused by previewd itself.
status=000
wait=1
[ -z "$caddy" ] || wait=120
deadline=$((SECONDS + ${CHECK_SECONDS:-$wait}))
command -v curl >/dev/null || { warn "curl is not installed, skipping the check."; deadline=0 status=skipped; }
while [ "$SECONDS" -lt "$deadline" ]; do
  status="$(curl -s -o /dev/null -m 10 -w '%{http_code}' -X POST "$webhook" || true)"
  [ "$status" = 401 ] && break
  sleep 5
done
if [ "$status" = 401 ]; then
  echo "It is reachable and has a valid certificate."
elif [ "$status" != skipped ]; then
  warn "no answer from previewd there (HTTP $status)."
  if [ -n "$caddy" ]; then
    warn "Check that $(setting WEBHOOK_HOST) and *.$domain point to this machine and that ports 80 and 443"
    warn "are open. Certificate errors are in: docker compose -f deploy/docker-compose.yml logs caddy"
  else
    warn "Let your reverse proxy send https://*.$domain to http://${listen:-127.0.0.1:8080}"
    warn "with the original Host header, see docs/proxy.md. Then run this again to check."
  fi
fi

cat <<EOF

Add a webhook to each repository (Settings > Webhooks > Add webhook):
  Payload URL   $webhook
  Content type  application/json
  Secret        PREVIEWD_WEBHOOK_SECRET in $PWD/.env
  Events        Pull requests, Issue comments

Then add .preview/compose.yml to the repository and label a pull request
"$(setting PREVIEWD_LABEL | grep . || echo preview)". See docs/repository.md.
EOF
