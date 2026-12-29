#!/bin/sh
set -eu
mkdir -p /run/library /var/cache/library
if [ "$(id -u)" = "0" ]; then
  chown -R 10001:10001 /run/library /var/cache/library 2>/dev/null || true
  chmod 0775 /run/library /var/cache/library 2>/dev/null || true
  exec gosu 10001:10001 "$@"
fi
exec "$@"
