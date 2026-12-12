#!/bin/sh
# Keeps containers on this host away from cloud metadata services, which hand
# out credentials of the machine to anyone who can reach them.
#
#   previewd-guard         apply the rules and keep them in place
#   previewd-guard check   succeed if the rules are in place
#   previewd-guard remove  delete the rules
#
# BLOCK_CIDRS is a space-separated list of IPv4 ranges. An empty list turns
# the guard off. Port 53 stays open because some clouds answer DNS on the
# metadata address.
set -eu

CHAIN=PREVIEWD

# Docker and this container must use the same iptables variant.
find_iptables() {
  for ipt in iptables-nft iptables-legacy; do
    if "$ipt" -w -n -L DOCKER-USER >/dev/null 2>&1; then
      return 0
    fi
  done
  echo "guard: Docker has no DOCKER-USER chain on this host. Use Docker's iptables" \
    "firewall backend, or block $BLOCK_CIDRS yourself and set BLOCK_CIDRS to an empty value." >&2
  return 1
}

check() {
  [ -z "$BLOCK_CIDRS" ] && return 0
  find_iptables || return 1
  "$ipt" -w -C DOCKER-USER -j "$CHAIN" 2>/dev/null || return 1
  for cidr in $BLOCK_CIDRS; do
    "$ipt" -w -C "$CHAIN" -d "$cidr" -p tcp ! --dport 53 -j REJECT 2>/dev/null || return 1
  done
}

remove() {
  for ipt in iptables-nft iptables-legacy; do
    "$ipt" -w -D DOCKER-USER -j "$CHAIN" 2>/dev/null || true
    "$ipt" -w -F "$CHAIN" 2>/dev/null || true
    "$ipt" -w -X "$CHAIN" 2>/dev/null || true
  done
}

apply() {
  find_iptables || return 1
  "$ipt" -w -N "$CHAIN" 2>/dev/null || "$ipt" -w -F "$CHAIN"
  for cidr in $BLOCK_CIDRS; do
    "$ipt" -w -A "$CHAIN" -d "$cidr" -p tcp ! --dport 53 -j REJECT
  done
  "$ipt" -w -C DOCKER-USER -j "$CHAIN" 2>/dev/null || "$ipt" -w -I DOCKER-USER -j "$CHAIN"
  echo "guard: containers cannot reach $BLOCK_CIDRS"
}

BLOCK_CIDRS="${BLOCK_CIDRS:-}"
case "${1:-run}" in
check) check ;;
remove) remove ;;
run)
  trap 'exit 0' TERM INT
  if [ -z "$BLOCK_CIDRS" ]; then
    remove
    echo "guard: BLOCK_CIDRS is empty, nothing is blocked"
  fi
  # The rules stay when this container stops: previews may outlive it.
  while :; do
    check 2>/dev/null || apply || true
    sleep 30 &
    wait $!
  done
  ;;
*)
  echo "usage: previewd-guard [check|remove]" >&2
  exit 2
  ;;
esac
