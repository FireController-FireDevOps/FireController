#!/bin/sh
# Runs once before the page picture service, as the only step allowed to change
# the container's network; see docs/page-pictures.md#on-kubernetes. The service
# talks to FireController through Unix sockets, so every interface but loopback
# is switched off. That holds on any network plugin, whatever its routes.
set -eu
for path in /sys/class/net/*; do
  dev=${path##*/}
  [ "$dev" = lo ] || ip link set dev "$dev" down
done
[ -z "$(ip -4 route show)$(ip -6 route show)" ]
[ -z "$(ip -o link show up | grep -v '^[0-9]*: lo:')" ]
