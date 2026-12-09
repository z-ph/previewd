#!/usr/bin/env bash
# Integration tests against a real Docker daemon and a real Caddy.
#
#   test/integration/run.sh            # uses the current docker context
#   DOCKER_HOST=ssh://host test/integration/run.sh
#
# Everything runs in containers on that daemon: Caddy (tls internal, hosts
# *.preview.localhost, Admin API only on a unix socket in a volume) and a
# runner container with the test binary, which drives docker through the
# mounted socket and plays previewd (Caddy's on-demand TLS "ask" endpoint).
# All resources carry a run id and are removed on exit, including compose
# projects the test created.
set -euo pipefail
cd "$(dirname "$0")/../.."

RUN="pvit$(date +%s)$$"
NET="$RUN-ingress"
INTERNAL="$RUN-internal"
ADMIN_VOL="$RUN-admin"
CADDY="$RUN-caddy"
RUNNER="$RUN-runner"
IMAGE="previewd-it:$RUN"
CADDY_IMAGE="${CADDY_IMAGE:-caddy:2.11-alpine}"

cleanup() {
  set +e
  docker rm -f "$RUNNER" "$CADDY" >/dev/null 2>&1
  # Compose projects of this run are named it-<run>-<hash>-pr-<n>.
  for p in $(docker ps -a --format '{{.Label "com.docker.compose.project"}}' | grep "^it-$RUN-" | sort -u); do
    docker compose -p "$p" down --volumes --remove-orphans --rmi local >/dev/null 2>&1
  done
  docker network rm "$NET" "$INTERNAL" >/dev/null 2>&1
  docker volume rm "$ADMIN_VOL" >/dev/null 2>&1
  docker image rm "$IMAGE" >/dev/null 2>&1
}
trap cleanup EXIT

echo "== build test image"
docker build -q -t "$IMAGE" -f test/integration/Dockerfile . >/dev/null

echo "== start caddy ($CADDY_IMAGE)"
docker network create "$NET" >/dev/null
docker network create "$INTERNAL" >/dev/null
docker volume create "$ADMIN_VOL" >/dev/null
docker create --name "$CADDY" --network "$INTERNAL" -v "$ADMIN_VOL:/run/caddy-admin" \
  "$CADDY_IMAGE" caddy run --config /etc/caddy/previewd.json >/dev/null
docker network connect "$NET" "$CADDY"
cfg="$(mktemp)"
cat >"$cfg" <<JSON
{
  "admin": {"listen": "unix//run/caddy-admin/admin.sock|0660"},
  "apps": {
    "http": {"servers": {"previewd": {
      "listen": [":443"],
      "routes": [],
      "tls_connection_policies": [{}]
    }}},
    "tls": {"automation": {
      "policies": [{"issuers": [{"module": "internal"}], "on_demand": true}],
      "on_demand": {"permission": {"module": "http", "endpoint": "http://$RUNNER:9999/ask"}}
    }}
  }
}
JSON
docker cp "$cfg" "$CADDY:/etc/caddy/previewd.json" >/dev/null
rm -f "$cfg"
docker start "$CADDY" >/dev/null

echo "== run tests"
docker run --name "$RUNNER" --network "$INTERNAL" \
  -v /var/run/docker.sock:/var/run/docker.sock -v "$ADMIN_VOL:/run/caddy-admin" \
  -e IT_RUN="$RUN" -e IT_NETWORK="$NET" -e IT_CADDY="$CADDY" -e IT_RUNNER="$RUNNER" \
  -e IT_ADMIN=unix:///run/caddy-admin/admin.sock -e IT_TESTDATA=/testdata \
  -e IT_SECRET=leaked-from-runner \
  "$IMAGE" "$@" || { status=$?; echo "== caddy logs"; docker logs --tail 50 "$CADDY" 2>&1; exit $status; }
