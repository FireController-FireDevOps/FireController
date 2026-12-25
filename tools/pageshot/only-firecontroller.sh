#!/bin/sh
# Runs once before the page picture service, as the only step allowed to change
# the container's network; see docs/page-pictures.md#on-kubernetes. It removes
# the IPv4 default route, retains the FireController service route, and clears
# current IPv6 addressing on eth0. This snapshot is not persistent IPv6
# disablement. The supported directly connected IPv4 pod subnet must retain
# its on-link route and cover the controller pods after default-route removal.
# The operator verifies persistent IPv4-only networking, that return path and
# enforced NetworkPolicy before enabling pictures. Routed /32 or unknown pod
# networks are unsupported; this script does not validate the CNI topology.
set -eu
dev=eth0
# An unsuccessful route inspection is not evidence that no route exists.
default_routes=$(ip -4 route show default dev "$dev") || exit $?
gateway=$(awk '{print $3; exit}' <<EOF
$default_routes
EOF
) || exit $?
if [ -n "$gateway" ]; then # empty when this step runs again in the same container
  ip -4 route replace "$FIRECONTROLLER_SERVICE_HOST/32" via "$gateway" dev "$dev"
  ip -4 route del default dev "$dev"
fi
ip link set dev "$dev" addrgenmode none
ip -6 addr flush dev "$dev"
ip -6 route flush table local dev "$dev" # one-way multicast needs no address
remaining_default=$(ip -4 route show default) || exit $?
remaining_ipv6=$(ip -6 addr show dev "$dev") || exit $?
# This is only a final snapshot, not a persistent IPv6 disablement guarantee.
remaining_ipv6_routes=$(ip -6 route show table all type unicast) || exit $?
[ -z "$remaining_default$remaining_ipv6$remaining_ipv6_routes" ]
