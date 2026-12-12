#!/bin/sh
# Starts Caddy with the routes it had before, so that previews survive a
# restart. When the base configuration changed (Caddyfile or .env), Caddy
# starts from the new one; previewd adds the routes again when it starts and
# on every pass.
#
#   start.sh           run Caddy
#   start.sh changed   print yes if the running base configuration is outdated
set -eu

file=/etc/caddy/Caddyfile
base=/config/previewd-base.json
new="$(caddy adapt --config "$file")"

same=no
[ "$new" = "$(cat "$base" 2>/dev/null)" ] && same=yes

if [ "${1:-}" = changed ]; then
  [ "$same" = yes ] || echo yes
  exit 0
fi

# A crash leaves the socket behind, and the health check would believe it.
rm -f /run/caddy/admin.sock
if [ "$same" = yes ]; then
  exec caddy run --config "$file" --resume
fi
rm -f /config/caddy/autosave.json # never resume from an older base
printf '%s\n' "$new" >"$base"
exec caddy run --config "$file"
