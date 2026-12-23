#!/bin/sh
# Runs once before the page picture service, as the only step allowed to change
# the container's network; see docs/page-pictures.md#on-kubernetes. It leaves one
# way out of the container network, to the FireController service, and turns IPv6 off: a cluster network
# rule covers only the addresses it knows, which often leaves IPv6 open.
set -eu
dev=eth0
gateway=$(ip -4 route show default dev "$dev" | awk '{print $3; exit}')
if [ -n "$gateway" ]; then # empty when this step runs again in the same container
  ip -4 route replace "$FIRECONTROLLER_SERVICE_HOST/32" via "$gateway" dev "$dev"
  ip -4 route del default dev "$dev"
fi
ip link set dev "$dev" addrgenmode none
ip -6 addr flush dev "$dev"
ip -6 route flush table local dev "$dev" # one-way multicast needs no address
[ -z "$(ip -4 route show default)$(ip -6 addr show dev "$dev")" ]
