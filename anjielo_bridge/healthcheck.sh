#!/bin/sh
# Docker health check: the bridge's API answers. It listens on the host's
# "hassio" interface (or on every interface, which includes it); see run.sh.
host="$(ip -4 -o addr show dev hassio 2>/dev/null | awk '{split($4, a, "/"); print a[1]; exit}')"
exec curl -fs -o /dev/null --max-time 4 "http://${host:-127.0.0.1}:8565/api/health"
