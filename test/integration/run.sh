#!/usr/bin/env bash
# Integration tests against a real Docker daemon.
#
#   test/integration/run.sh            # uses the current docker context
#   DOCKER_HOST=ssh://host test/integration/run.sh
#
# The test binary runs in a container on that daemon. It drives docker through
# the mounted socket and plays previewd. All resources carry a run id and are
# removed on exit, including compose projects the test created.
set -euo pipefail
cd "$(dirname "$0")/../.."

RUN="pvit$(date +%s)$$"
NET="$RUN-previews"
RUNNER="$RUN-runner"
IMAGE="previewd-it:$RUN"

cleanup() {
  set +e
  docker rm -f "$RUNNER" >/dev/null 2>&1
  # Compose projects of this run are named it-<run>-<hash>-pr-<n>.
  for p in $(docker ps -a --format '{{.Label "com.docker.compose.project"}}' | grep "^it-$RUN-" | sort -u); do
    docker compose -p "$p" down --volumes --remove-orphans --rmi local >/dev/null 2>&1
  done
  docker network rm "$NET" >/dev/null 2>&1
  docker image rm "$IMAGE" >/dev/null 2>&1
}
trap cleanup EXIT

echo "== build test image"
docker build -q -t "$IMAGE" -f test/integration/Dockerfile . >/dev/null
docker network create "$NET" >/dev/null

echo "== run tests"
docker run --name "$RUNNER" --network "$NET" -v /var/run/docker.sock:/var/run/docker.sock \
  -e IT_RUN="$RUN" -e IT_NETWORK="$NET" -e IT_RUNNER="$RUNNER" -e IT_TESTDATA=/testdata \
  -e IT_SECRET=leaked-from-runner "$IMAGE" "$@"
