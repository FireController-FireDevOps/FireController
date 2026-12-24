#!/bin/sh
# Runs once before the page picture service, as the only step allowed to change
# the container's network; see docs/page-pictures.md#on-kubernetes. It removes
# the default route, retains the FireController service route, and turns IPv6
# off. The connected pod-subnet route remains; enforced NetworkPolicy is
# required to block other pods on that subnet.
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
