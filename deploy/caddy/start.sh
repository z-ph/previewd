#!/bin/sh
# Starts Caddy with the routes it had before, so that previews survive a
# restart. When the base configuration changed (Caddyfile or .env), Caddy
# starts from the new one; previewd adds the routes again when it starts and
# on every pass.
#
#   start.sh           run Caddy
#   start.sh changed   succeed if the running base configuration is outdated
set -eu

file=/etc/caddy/Caddyfile
base=/config/previewd-base.json
new="$(caddy adapt --config "$file")"

if [ "$new" = "$(cat "$base" 2>/dev/null)" ]; then
  [ "${1:-}" = changed ] && exit 1
  exec caddy run --config "$file" --resume
fi
[ "${1:-}" = changed ] && exit 0
printf '%s\n' "$new" >"$base"
exec caddy run --config "$file"
