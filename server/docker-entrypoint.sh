#!/bin/sh
set -eu
mkdir -p /run/library /var/cache/library 2>/dev/null || true
if [ "$(id -u)" = "0" ]; then
  exec /usr/local/bin/library-server drop-privs 10001:10001 -- /usr/local/bin/library-server "$@"
fi
exec /usr/local/bin/library-server "$@"
