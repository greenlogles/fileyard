#!/bin/sh
# Entry point for the container image.
#
# The server does not need root and the image does not run as root by default.
# This script exists for the one case that cannot be solved with the image
# alone: a bind-mounted host directory owned by some other uid, where the files
# already on disk must stay readable both to FileYard and to whatever put them
# there over rsync or SMB.
#
# Two ways to set the identity, and they do not overlap:
#
#   user: "1001:1001"      Docker's own mechanism. The container never runs as
#                          root at all, which is the better option. Nothing here
#                          runs; the process starts as that uid directly.
#
#   PUID=1001 PGID=1001    The linuxserver.io convention, for when the mounted
#                          directory's ownership cannot be changed on the host.
#                          Requires starting as root (user: "0:0") so this can
#                          adopt the ids and drop privileges before exec.
#
# Either way the server itself never runs as root.
set -e

# Not root: whatever uid Docker was told to use is already in effect, so there
# is nothing to adopt and no privilege to drop.
if [ "$(id -u)" != "0" ]; then
    if [ -n "${PUID}${PGID}" ]; then
        echo "fileyard: PUID/PGID are ignored because the container is not running as root;" >&2
        echo "        it is already running as uid $(id -u) gid $(id -g)." >&2
        echo "        Use either 'user:' in compose or PUID/PGID with user: \"0:0\", not both." >&2
    fi
    exec /usr/local/bin/fileyard "$@"
fi

PUID="${PUID:-1000}"
PGID="${PGID:-1000}"
DATA="${FILEYARD_DATA:-/data}"

# Reshape the built-in account to the requested ids rather than creating a new
# one, so the name in logs and file listings stays "fileyard".
if [ "$(id -g fileyard)" != "$PGID" ]; then
    delgroup fileyard 2>/dev/null || true
    addgroup -g "$PGID" fileyard 2>/dev/null || true
fi
if [ "$(id -u fileyard)" != "$PUID" ]; then
    deluser fileyard 2>/dev/null || true
    adduser -D -H -u "$PUID" -G fileyard -h "$DATA" fileyard 2>/dev/null || true
fi

# Only the data root and its immediate scaffolding, never a recursive chown of
# the whole tree: on a large library that would take minutes at every start, and
# on a bind mount shared with other tools it would rewrite ownership the operator
# deliberately set. If deeper files are unreadable, the admin panel's storage
# check reports exactly which ones.
if [ -d "$DATA" ]; then
    chown "$PUID:$PGID" "$DATA" 2>/dev/null || true
    [ -d "$DATA/spaces" ] && chown "$PUID:$PGID" "$DATA/spaces" 2>/dev/null || true
fi

echo "fileyard: starting as uid $PUID gid $PGID"
exec su-exec "$PUID:$PGID" /usr/local/bin/fileyard "$@"
